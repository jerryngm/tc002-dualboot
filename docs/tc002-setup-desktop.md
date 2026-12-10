# TC002 Dual-boot Setup desktop app

TC002 Dual-boot Setup is a desktop app for the whole TC002 setup. It connects to a stock clock over Wi-Fi ADB to check, back up and install dual-boot. It prepares the USB drive, stages apps and settings on `TC002BOOT`, and covers maintenance, recovery and the experimental internal res install. It uses the same engine as the CLI. [Dual-boot guide](tc002-brand-new-dualboot-guide.md) · [CLI reference](../host/tc002-tool/README.md)

## Choose a workflow

For a stock clock, select **Start setup**. The numbered rail goes through **Install dual-boot**, **Prepare USB drive**, then **Choose USB apps**.

- **Install dual-boot** connects to the clock's IP on port 5555, shows its status, previews the boot-setting change and takes a backup before it writes. Stock firmware accepts ADB commands from anyone on the network without pairing, so run it on a network you trust.
- **Prepare USB drive** *(Experimental)* lists removable USB disks only and writes and verifies the bundled TC002 USB image. Built-in flashing has not yet been tested on Linux or Windows — if it does not work on your system, flash `tc002-usb-boot.img.xz` with **balenaEtcher** (or Raspberry Pi Imager) using the download link shown on the screen, then continue to **Choose USB apps**.
- **Choose USB apps** runs the guided setup on the mounted `TC002BOOT` drive, previews what it will download, writes to the drive and then ejects it.

**Software on the clock** (under Manage) installs to the clock's internal storage over Wi-Fi and works without the USB drive. Its **Command-line tools** card checks, installs or removes nshbox at `/data/bin/nshbox`. The upload is verified on the clock before it takes that name, and no command links are created. Its **Atomicstack** card opens the experimental internal res screen. **Choose USB apps** only writes the drive, so put the tools on the clock here.

**Maintenance** covers backups, RAM unlock, updating the boot helper, the switcher password and crash logs. Its **Recovery** group removes dual-boot or restores block 4 from a verified backup. **Experimental** installs or restores the internal res image. Install builds the Atomicstack image inside the app from this clock's newest verified backup (`mtd3-res.bin`, checked against `SHA256SUMS.txt`) and the pinned Atomicstack release, whose SHA-256 is checked after download. No Docker or other tools are needed. The screen shows the backup's date and digest, then the built image's digest and size. Before the write, the clock's own kernel mounts the image read-only as a check; when free memory or loop devices are missing, the check is skipped and the log says so. Using your own image file is under **Advanced**. Restore can use the same backup or a chosen `mtd3-res.bin`. The write runs on the clock by itself: it stops the stock interface (which also turns Wi-Fi off), writes, logs the result to `/data` and restarts. The screen shows staging, writing on the clock, waiting for the restart and verifying; Cancel is hidden until the clock has started writing, and after that it only stops the app from waiting. The clock always restarts, so there is no "No reboot" option. Built images contain this clock's own interface files, so they are never shared.

**If the clock comes back at a new IP.** Stock firmware, Atomicstack and the USB system each get their own DHCP lease, so a restart (after Install dual-boot or an internal res write) can give the clock a different address. The app first waits at the old address. After 20 seconds it also scans this computer's private networks (at most the /24 around this computer's address) for port 5555, about once every 15 seconds. It continues only where the clock reports the same device ID it had before the restart, so another clock or device is never used. When it finds the clock, the title-bar chip and every screen switch to the new address. While the app waits, the screen also shows **Can't find the clock? Enter its new IP**: type the address from your router's device list, and the app checks that address in the same way.

Every step that writes to the clock or erases a drive first opens a warning. You confirm it by typing the word shown or holding the button for three seconds. Enter alone, Escape or a single click never confirm. While flash or drive writes are in progress, cancelling is disabled.

## Get and open the app

Download the latest package for your OS and processor from **[GitHub Releases](https://github.com/jerryngm/tc002-dualboot/releases)** (or from the `tc002-gui-dist` artifact of a CI run). Intel and AMD computers use `amd64`. Apple silicon and other ARM64 computers use `arm64`. Check your download against `SHA256SUMS-GUI.txt`. [Release workflow](../.github/workflows/release.yml) · [CI workflow](../.github/workflows/tc002-dualboot-ci.yml)

- **Windows** — Open the matching `tc002-dualboot-setup-windows-*.exe`. The desktop executable opens without a console.
- **macOS** — Extract the matching `tc002-dualboot-setup-darwin-*.zip` and open **TC002 Dual-boot Setup.app**. The bundle is ad-hoc signed (unnotarized). If macOS blocks a package you have verified, try opening it once, then go to **System Settings → Privacy & Security → Open Anyway**. [Apple's instructions](https://support.apple.com/en-au/102445) If connecting to the clock fails with `no route to host` after updating to a new release, click **Open Local Network settings** (or open **System Settings → Privacy & Security → Local Network**), toggle **TC002 Dual-boot Setup** off and back on (and remove older copies of `TC002 Dual-boot Setup.app`), then quit and reopen the app.
- **Linux** — Run `chmod +x tc002-dualboot-setup-linux-amd64` and then `./tc002-dualboot-setup-linux-amd64` (substituting `arm64` on an ARM64 computer).

The app opens in an isolated Chrome, Edge, or Chromium window when it finds one, with the default browser as a fallback. Clock operations need the clock on the same network. Downloading USB packages needs internet access.

## Run from source

From `host/tc002-tool`, run `go run ./cmd/tc002-gui`. To open the browser yourself, add `-no-browser` and use the one-time link printed in the terminal. For cross-builds, use `make docker-cross` or `make cross` with Go and Python 3 installed. Packages are written to `dist/`. [Host Makefile](../host/tc002-tool/Makefile)

## Architecture and session security

The Go launcher starts the embedded web UI on an ephemeral IPv4 loopback port. A one-time launch token is exchanged for an HttpOnly, SameSite=Strict session cookie. The server checks the host and origin, requires a matching origin for POSTs, and restricts the frontend with a content security policy. Keep the launch link private. [Launcher](../host/tc002-tool/cmd/tc002-gui/main.go) · [Local HTTP server](../host/tc002-tool/internal/gui/server.go)

The browser receives progress and prompts over Server-Sent Events. The session coordinates one operation at a time and ends when the window stops sending heartbeats. The browser UI and CLI share the USB provisioning flow and installer engine. [Session handling](../host/tc002-tool/internal/gui/session.go) · [Shared setup flow](../host/tc002-tool/internal/setupflow) · [Installer](../host/tc002-tool/internal/installer)
