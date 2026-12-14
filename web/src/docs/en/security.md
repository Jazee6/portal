# Security

## The link and Join Code are passwords

Anyone with the link or Join Code can join directly, with the Access Level set by `--access` (Full by default). Full has every permission of the system user running Portal: control the desktop, run commands, read and write files.

- If you suspect a leak, press `r` to replace the link and Join Code and `K` to kick everyone.
- The terminal shows each newcomer's display name and region.
- For tighter control:
  - `--approve`: approve each visitor in the terminal and compare the Verification Code shown on their page;
  - `--one-time`: the link works once;
  - `--access view`: watch only;
  - `--root <dir>`: share a single directory.

## Encryption

- The part of the link after `#` is the key. Browsers never send it to any server.
- Signaling between the Host and the browser is end-to-end encrypted with keys derived from it; the Beacon can neither read nor alter it.
- Video, input, Shell and files travel over WebRTC, encrypted with DTLS / SRTP. A TURN relay only sees ciphertext.
- The Host reveals its network address only after admitting someone.
- Join Codes are authenticated with CPace: the password never passes through a server and intercepted messages cannot be brute-forced offline. Each code allows one attempt, and the Host pauses Join Codes after 5 failures in a row.

## What the Beacon sees

Only metadata: the Portal number, both sides' IP addresses, connection times, and which connections were admitted or kicked. Display names, Access Levels and all content are encrypted and invisible to it.

## You must trust the web origin

The web page's code is served by the Beacon's origin. **Whoever controls that origin can read the key in the link and join as you.** So you have to trust whoever serves the page: the official instance, or a Beacon you [deploy yourself](/docs/self-host).

To make this checkable, the web build is reproducible: building the same commit on any machine gives byte-identical output. To verify the live page:

```sh
curl -s {origin}/version.json          # note webCommit
git clone https://github.com/Jazee6/portal && cd portal
git checkout <webCommit>
bun install --frozen-lockfile
bun run --filter @portal/web build
bun scripts/verify-web.ts {origin}     # downloads every live file and compares
```

Every Host release also includes `web-build.json` and `web-SHA256SUMS` for the same commit.

## Threat model

| Threat | Outcome | Mitigation |
|---|---|---|
| Link or Join Code leaks | A third party can join | The terminal shows everyone who joins; `r` to rotate, `k` / `K` to kick; `--approve`, `--one-time`, `--access view` |
| Beacon eavesdrops | Sees metadata only | End-to-end encrypted signaling |
| Beacon tampers with signaling | Fails | Authenticated messages; DTLS fingerprints sent over the encrypted channel |
| Web origin compromised or malicious | Can read the key and impersonate | Trust the origin; reproducible builds; self-host |
| TURN relay | Sees ciphertext only | — |
| Guessing Portal numbers | Cannot join without the key | Rate limits |
| Guessing a Join Code | One attempt per code; paused after 5 failures in a row | CPace; single use; per-IP rate limits |
| Someone joins with Full | Has every permission of the current system user | `--access view`, `--no-*`, `--root` |

## What stays on the machine

The Host writes no config, logs or credentials; links and Join Codes stop working when it exits. The cache directory holds only the Host itself and OpenH264 if it was needed. Commands run in Shell go into your shell history as usual.

## Reporting a vulnerability

Please don't report security issues in public issues. Submit them privately through GitHub's [private vulnerability reporting](https://github.com/Jazee6/portal/security/advisories/new) and we will get back to you.
