package main

import (
	"bytes"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skip2/go-qrcode"
)

var pairToken = strings.Repeat("a", 64)

func env(token string) func(string) string {
	return func(key string) string {
		if key == "HOMELAB_TOKEN" {
			return token
		}
		return ""
	}
}

// Same cases as the app's validator and scripts/make-pairing-qr.swift --self-test.
func TestPairingOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"https://homelab.example.com":            "https://homelab.example.com",
		"https://homelab.example.com/":           "https://homelab.example.com",
		"  https://homelab.example.com:8443/ \n": "https://homelab.example.com:8443",
		"https://homelab.example.com:1":          "https://homelab.example.com:1",
		"https://homelab.example.com:65535":      "https://homelab.example.com:65535",
		"https://192.168.1.10:8443":              "https://192.168.1.10:8443",
		"https://[fd00::1]:8443":                 "https://[fd00::1]:8443",
		"http://homelab.example.com":             "",
		"HTTPS://homelab.example.com":            "",
		"homelab.example.com":                    "",
		"//homelab.example.com":                  "",
		"https://user@homelab.example.com":       "",
		"https://user:pass@homelab.example.com":  "",
		"https://homelab.example.com:0":          "",
		"https://homelab.example.com:65536":      "",
		"https://homelab.example.com:":           "",
		"https://homelab.example.com?x=1":        "",
		"https://homelab.example.com/?":          "",
		"https://homelab.example.com#x":          "",
		"https://homelab.example.com/#":          "",
		"https://homelab.example.com/api":        "",
		"https://homelab.example.com//":          "",
		"https://:443":                           "",
		"https://":                               "",
		"":                                       "",
	} {
		got, err := pairingOrigin(raw)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q: got %q, %v; want %q", raw, got, err, want)
		}
	}
}

func TestPairingPayload(t *testing.T) {
	data, err := pairingJSON("https://homelab.example.com", "tok<&>en")
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"kind":"homelab-overseer","version":1,"backendURL":"https://homelab.example.com","token":"tok<&>en"}`; string(data) != want {
		t.Fatalf("got %s", data)
	}
	for token, ok := range map[string]bool{pairToken: true, strings.Repeat("a", 31): false, strings.Repeat("a", 257): false,
		strings.Repeat("a", 40) + " x": false, strings.Repeat("é", 20): false, strings.Repeat("a", 40) + "\x7f": false} {
		if validPairingToken(token) != ok {
			t.Errorf("%q: want %v", token, ok)
		}
	}
}

func TestPairTerminal(t *testing.T) {
	var out, errs bytes.Buffer
	if code := runPair([]string{"--url", "https://homelab.example.com/"}, &out, &errs, env(pairToken)); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	// At least version 1 (21 modules) plus a 4-module quiet zone each side: 29 modules, 15 lines.
	if len(lines) < 15 || !strings.ContainsAny(out.String(), "█▀▄") {
		t.Fatalf("unexpected output:\n%s", out.String())
	}
	if strings.Contains(out.String()+errs.String(), pairToken) || !strings.Contains(errs.String(), "reusable API credential") ||
		!strings.Contains(errs.String(), "https://homelab.example.com") {
		t.Fatal(errs.String())
	}
	for _, tc := range []struct {
		args  []string
		token string
		code  int
	}{
		{[]string{"-url", "https://homelab.example.com"}, pairToken, 0},
		{[]string{}, pairToken, 2},
		{[]string{"--url", "https://h.example", "extra"}, pairToken, 2},
		{[]string{"--colour", "red"}, pairToken, 2},
		{[]string{"--url", "http://homelab.example.com"}, pairToken, 1},
		{[]string{"--url", "https://homelab.example.com"}, "short", 1},
		{[]string{"--url", "https://homelab.example.com"}, "", 1},
	} {
		out.Reset()
		errs.Reset()
		if code := runPair(tc.args, &out, &errs, env(tc.token)); code != tc.code {
			t.Errorf("%v: exit %d, want %d", tc.args, code, tc.code)
		}
		if tc.code != 0 && out.Len() != 0 {
			t.Errorf("%v: printed a code on failure", tc.args)
		}
	}
}

// The half-block rendering decodes back to exactly the module bitmap, odd heights included.
func TestRenderTerminalRoundTrip(t *testing.T) {
	code, err := qrcode.New("homelab", qrcode.Medium)
	if err != nil {
		t.Fatal(err)
	}
	for _, bitmap := range [][][]bool{code.Bitmap(), code.Bitmap()[:len(code.Bitmap())-1]} {
		var got [][]bool
		for _, line := range strings.Split(strings.TrimSuffix(renderTerminal(bitmap), "\n"), "\n") {
			line = strings.TrimSuffix(strings.TrimPrefix(line, "\x1b[30;107m"), "\x1b[0m")
			var top, bottom []bool
			for _, r := range line {
				top, bottom = append(top, r == '█' || r == '▀'), append(bottom, r == '█' || r == '▄')
			}
			got = append(got, top, bottom)
		}
		if len(bitmap)%2 == 1 {
			got = got[:len(got)-1]
		}
		if fmt.Sprint(got) != fmt.Sprint(bitmap) {
			t.Fatal("rendering does not match the bitmap")
		}
	}
}

func TestPairPNG(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pair.png")
	var out, errs bytes.Buffer
	if code := runPair([]string{"--url", "https://homelab.example.com", "--png", path}, &out, &errs, env(pairToken)); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	if out.Len() != 0 || !strings.Contains(errs.String(), "Delete the file") {
		t.Fatal("unexpected output")
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("mode", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if img, err := png.Decode(f); err != nil || img.Bounds().Dx() < 200 {
		t.Fatal("not a valid PNG", err)
	}
	before, _ := os.ReadFile(path)
	if code := runPair([]string{"--url", "https://other.example.com", "--png", path}, &out, &errs, env(pairToken)); code != 1 {
		t.Fatal("overwrote an existing file")
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("existing file modified")
	}
	link := filepath.Join(t.TempDir(), "link.png")
	if err := os.Symlink(filepath.Join(t.TempDir(), "target.png"), link); err != nil {
		t.Skip("symlinks unavailable")
	}
	if code := runPair([]string{"--url", "https://homelab.example.com", "--png", link}, &out, &errs, env(pairToken)); code != 1 {
		t.Fatal("followed a symlink")
	}
}
