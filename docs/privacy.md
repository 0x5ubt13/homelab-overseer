---
title: Privacy policy
permalink: /privacy/
---

# Homelab Overseer privacy policy

_Last updated: 31 December 2026_

Homelab Overseer is an iPhone app for checking the status of your own homelab. It is
made by an individual developer ([@0x5ubt13](https://github.com/0x5ubt13)). The short
version: **the developer collects no data about you.** There are no accounts,
analytics, advertising, tracking or third-party SDKs.

## What the app stores, and where

Everything below stays on your iPhone unless you send it somewhere yourself.

| Data | Where it is kept | Purpose |
| --- | --- | --- |
| Your server's address and access token | iOS Keychain, this device only | Connecting to your own server |
| App settings | App preferences on the device | Remembering your choices |
| The last status snapshot (optional) | App storage on the device, excluded from backups | Showing your lab when offline |
| Network scan results you choose to save | App storage on the device | Scan history and comparisons |
| Whether you have left a tip | App preferences on the device | Showing a thank-you message |

Assistant conversations are not saved; they are lost when you close the app. You can
delete saved scans (**Delete Scan History**) and the connection data (**Delete Connection and Local Data**) from the app's settings, and deleting the
app removes everything it stored.

## Network connections

The app only connects to:

- **The server you pair it with.** This is software you run yourself (for example
  the open-source [Homelab Overseer API](https://github.com/0x5ubt13/homelab-overseer)).
  The developer has no access to it or to the data it returns.
- **Devices on your local network**, only when you run a scan or browse for
  services. This uses iOS's Local Network permission, which you can turn off in
  Settings.
- **Apple**, if you choose to leave a tip. Purchases are handled entirely by the App
  Store; the developer never sees your payment details. See
  [Apple's privacy policy](https://www.apple.com/legal/privacy/).

## Camera

The camera is used only to scan the pairing QR code, and only while the scanner is
open. Images are processed on the device and never stored or sent anywhere.

## On-device AI

Alert explanations and the assistant use Apple's on-device model. Your data is
processed on your iPhone and is not sent to the developer or to any cloud AI service.

## Children

The app is not directed at children and does not knowingly collect any data from
anyone.

## Changes

If this policy changes, the new version will be published on this page with a new
date.

## Contact

Questions about privacy: open an issue at
[github.com/0x5ubt13/homelab-overseer/issues](https://github.com/0x5ubt13/homelab-overseer/issues).
