package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/skip2/go-qrcode"
)

// `server pair --url https://host[:port] [--png path]` prints the app's pairing QR code.
// The payload matches the iOS app (ios/Pairing.swift) and scripts/make-pairing-qr.swift.
type pairingPayload struct {
	Kind       string `json:"kind"`
	Version    int    `json:"version"`
	BackendURL string `json:"backendURL"`
	Token      string `json:"token"`
}

const pairUsage = `Usage: HOMELAB_TOKEN=<token> server pair --url https://host[:port] [--png <path>]
  --url   the HTTPS origin the app connects to (no user, path, query or fragment)
  --png   write a PNG to this new file (mode 0600) instead of printing to the terminal
`

var errInvalidOrigin = errors.New("invalid backend URL: use https://host or https://host:port, without user, path, query or fragment")

// Mirrors ConnectionSettings.validateURL in the app: HTTPS, a host, an optional port
// 1–65535, no userinfo, path ("/" is allowed), query or fragment.
func pairingOrigin(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 512 || !strings.HasPrefix(raw, "https://") || u.Opaque != "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return "", errInvalidOrigin
	}
	host, port := u.Hostname(), u.Port()
	if host == "" || !hostHeader.MatchString(host) || strings.HasSuffix(u.Host, ":") {
		return "", errInvalidOrigin
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]" // IPv6 literal
	}
	if port == "" {
		return "https://" + host, nil
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", errInvalidOrigin
	}
	return "https://" + host + ":" + strconv.Itoa(n), nil
}

// Compact JSON in field order, without HTML escaping (tokens may contain < > &).
func pairingJSON(origin, token string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(pairingPayload{"homelab-overseer", 1, origin, token}); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// The server accepts any 32–256 non-whitespace characters; the app also requires printable ASCII.
func validPairingToken(token string) bool {
	if !validToken(token) {
		return false
	}
	for i := 0; i < len(token); i++ {
		if token[i] < 33 || token[i] > 126 {
			return false
		}
	}
	return true
}

// Half blocks pack two module rows per line. Explicit black-on-white colours keep the
// code scannable on dark and light terminals alike; the bitmap includes the quiet zone.
func renderTerminal(bitmap [][]bool) string {
	var b strings.Builder
	for y := 0; y < len(bitmap); y += 2 {
		b.WriteString("\x1b[30;107m")
		for x := range bitmap[y] {
			top, bottom := bitmap[y][x], y+1 < len(bitmap) && bitmap[y+1][x]
			switch {
			case top && bottom:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bottom:
				b.WriteString("▄")
			default:
				b.WriteString(" ")
			}
		}
		b.WriteString("\x1b[0m\n")
	}
	return b.String()
}

// Refuses to overwrite existing files or follow symlinks; private from creation.
func writeNewFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// Returns the process exit code. Messages never include the token or the payload.
func runPair(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rawURL := fs.String("url", "", "")
	pngPath := fs.String("png", "", "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *rawURL == "" {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, pairUsage)
			return 0
		}
		fmt.Fprint(stderr, pairUsage)
		return 2
	}
	token := getenv("HOMELAB_TOKEN")
	if !validPairingToken(token) {
		fmt.Fprintln(stderr, "HOMELAB_TOKEN must contain 32–256 printable ASCII characters without spaces")
		return 1
	}
	origin, err := pairingOrigin(*rawURL)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	payload, err := pairingJSON(origin, token)
	if err != nil {
		fmt.Fprintln(stderr, "cannot encode the pairing payload")
		return 1
	}
	code, err := qrcode.New(string(payload), qrcode.Medium)
	if err != nil {
		fmt.Fprintln(stderr, "cannot create the QR code")
		return 1
	}
	const warning = "Warning: this QR code contains a reusable API credential for %s.\n" +
		"Anyone who scans it gains read access to your homelab status. %s\n"
	if *pngPath != "" {
		data, err := code.PNG(-8)
		if err == nil {
			err = writeNewFile(*pngPath, data)
		}
		if err != nil {
			fmt.Fprintln(stderr, "cannot write the PNG: the file must not exist yet and its directory must be writable")
			return 1
		}
		fmt.Fprintf(stderr, warning, origin, "Delete the file after pairing.")
		return 0
	}
	fmt.Fprint(stdout, renderTerminal(code.Bitmap()))
	fmt.Fprintf(stderr, warning, origin, "Clear the screen and terminal history after pairing.")
	return 0
}
