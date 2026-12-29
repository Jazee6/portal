# Usage

## Run

Run one command on the machine you want to open:

```sh
# macOS / Linux
curl -fsSL {origin}/run | sh

# Windows (PowerShell)
irm {origin}/run.ps1 | iex
```

With flags:

```sh
curl -fsSL {origin}/run | sh -s -- --no-desktop
```

```powershell
& ([scriptblock]::Create((irm {origin}/run.ps1))) --no-desktop
```

The script downloads the Host into a cache directory (`~/.cache/portal/`, or `%LOCALAPPDATA%\portal\` on Windows), checks it against the release's `checksums.txt`, and runs it. A version that is already cached is not downloaded again; downloading a new version removes the old one.

You can also download the file for your platform from [GitHub Releases](https://github.com/Jazee6/portal/releases). On macOS and Linux, make it executable after unpacking:

```sh
gunzip portal-darwin-arm64.gz && chmod +x portal-darwin-arm64
./portal-darwin-arm64
```

The Host writes no config, logs or credentials: the link, Join Code and Host token live only in memory and stop working when it exits.

## Connect

The terminal shows a link, a QR code and a Join Code (such as `42-718305`). The other person opens the link, or enters the Join Code on the home page, and is in. They pick a display name the first time; it is reused after that and can be changed in Settings. A Join Code works once; a new one appears after it is used.

Keys in the terminal:

| Key | Action |
|---|---|
| `r` | Rotate: replace the link and Join Code with new ones; people already connected stay connected |
| `k` / `K` | Kick the selected person / everyone |
| `l` | Switch the selected person's Access Level (View / Full) |
| `d` | Take back input and lock it; press again to unlock |
| `g` | Give input to the selected person |
| `j` | Re-enable the Join Code after it was paused by 5 wrong guesses in a row |
| `Ctrl+C` | Close the Portal, disconnect everyone and end every Shell |

## Flags

| Flag | Effect |
|---|---|
| `--no-desktop` / `--no-shell` / `--no-files` | Disable that capability |
| `--no-join-code` | No Join Code; the link is the only way in |
| `--root <dir>` | Share only this directory (also disables Shell and Desktop) |
| `--access view` / `--access full` | Access Level for people who join; `full` by default |
| `--approve` | Approve each visitor in the terminal and compare a Verification Code (needs an interactive terminal) |
| `--one-time` | Rotate after each person joins, making the link single-use |
| `--beacon <url>` | Use a self-hosted Beacon; the `PORTAL_BEACON` environment variable also works. See [Self-hosting](/docs/self-host) |
| `--no-openh264` | Never download or use the OpenH264 software encoder |
| `--no-audio` | Don't forward System Audio |
| `--lang zh` / `--lang en` | Terminal interface language |
| `--version` | Print the version |
| `--licenses` | Print license information (including OpenH264 and third-party modules) |

## Access Level

- **Full**: control the desktop, use Shell, browse and transfer files. This is everything the system user running Portal can do.
- **View**: watch the desktop only.

Only one person controls the desktop at a time. The first person to join with Full gets input; others can request it.

## Quality and mode

The person controlling the desktop (whoever has input) can change these from the quality menu in the toolbar. They apply to everyone watching.

| Quality | |
|---|---|
| Auto (default) | Follows the connection, switching between 2560×1600 and 1920×1080 |
| Native | Full resolution, sharpest, needs a good connection |
| Clear | Up to 2560×1600 |
| Smooth | Up to 1920×1080, steadier on slow connections |

The mode sets the trade-off between latency and quality:

| Mode | |
|---|---|
| Balanced (default) | 60 fps, balances latency and quality |
| Low latency (experimental) | Up to 120 fps, blurrier when the picture changes |
| High quality (experimental) | Double bit rate; keeps the resolution and lowers the frame rate when bandwidth is short |

"Custom…" opens Settings → Desktop, where each option can be set on its own. The codec is chosen automatically; if the picture looks wrong, switch it to "H.264 only".

## System Audio

On macOS and Windows, everyone watching the desktop (View included) also hears the Host's System Audio and can mute it from the toolbar. The terminal shows whether System Audio is being forwarded. The Host keeps playing it locally.

## Input method

With a physical keyboard, Portal uses the Host's input method by default: keys go to the Host as they are, and the candidate window appears next to the text field on the Host. Switch this device's input method to English, and use the Host's own shortcut to switch input sources. To compose text on this device instead, change the input method under Settings → Desktop; the composed text is sent to the Host. Touch screens always use this device's input method.

## macOS

On first run macOS asks for two permissions. In System Settings → Privacy & Security, allow the terminal that runs Portal under:

- **Screen & System Audio Recording**, to capture the screen and System Audio. Restart the terminal after granting it.
- **Accessibility**, for keyboard and mouse. It takes effect immediately; without it, people can only watch.

macOS records these permissions under the terminal app, not under Portal. Other programs run from the same terminal can capture the screen and send input too. If that bothers you, turn them off in System Settings when you are done.

Files downloaded with `curl` are not blocked by Gatekeeper. A binary downloaded in a browser is blocked the first time: click "Open Anyway" at the bottom of System Settings → Privacy & Security, or run:

```sh
xattr -d com.apple.quarantine ./portal-darwin-arm64
```

## Windows

- On first run Windows Firewall asks whether to allow network access. Allowing private networks is enough.
- Running as a normal user, Portal cannot control windows that run as administrator. Run PowerShell as administrator when you need that.
- UAC prompts and the lock screen are on the secure desktop and cannot be captured or controlled. The picture freezes meanwhile and resumes on its own afterwards.
- The Host is not code-signed yet, so SmartScreen or Defender may block or flag it.
- When there is no H.264 encoder (such as on N editions without Media Foundation), the Host downloads OpenH264 from Cisco (OpenH264 Video Codec provided by Cisco Systems, Inc.), checks its hash and keeps it under `openh264/` in the cache directory.

## Linux

Desktop is not supported on Linux yet. Shell and Files work, including on headless servers.

## Browsers

Current Chrome, Edge, Firefox and Safari are supported. These only work in Chromium-based browsers (Chrome, Edge):

- capturing system shortcuts in full screen (Keyboard Lock);
- saving large downloads straight to disk, with resume.

## Known limitations

- No unattended access: Portal works only while it runs in a terminal and does not start at boot.
- UAC prompts and the lock screen on Windows cannot be controlled remotely.
- Desktop is not supported on Linux yet.
- Commands run in Shell go into your shell history as usual, and uploads and deletions in Files are real changes.

## Licenses

Portal is released under Apache-2.0. Run the Host with `--licenses` to see the notices for the third-party software it includes; those for the web page are at [{origin}/licenses.txt]({origin}/licenses.txt).

## Clean up

To remove Portal, delete the cache directory: `~/.cache/portal/` (macOS / Linux) or `%LOCALAPPDATA%\portal\` (Windows).
