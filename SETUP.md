# Setting up CraftWarden

This takes you from nothing to a Minecraft server your friends can join.
CraftWarden is one program. It needs no database and no Java: it downloads the
Java each server needs.

1. [What you need](#1-what-you-need)
2. [Get CraftWarden](#2-get-craftwarden)
3. [Start it](#3-start-it) on Linux, Windows or Mac
4. [Create your account](#4-create-your-account)
5. [Create a Minecraft server](#5-create-a-minecraft-server)
6. [Let friends join](#6-let-friends-join)
7. [Keep it running](#7-keep-it-running)
8. [Update, move or remove it](#8-update-move-or-remove-it)

[What has been tested](#what-has-been-tested) says how sure you can be that it
works on your computer.

## 1. What you need

- A 64-bit computer with Linux, Windows 10 or 11, or macOS, that stays on while
  people play.
- Memory: 4 GB for a small server, on top of what the computer uses itself.
  Large modpacks want 8 GB or more.
- Disk: a few GB for each server, and more for backups.
- An internet connection. Minecraft, Java, mods and plugins are downloaded.

Run it as your ordinary user, not as root or an administrator. Mods and plugins
run as that user too.

## 2. Get CraftWarden

### Download it

Take the file for your computer from the
[latest release](https://github.com/XoutDragon/CraftWarden/releases/latest). If
that page is empty or missing, nothing has been released yet:
[build it](#or-build-it-yourself) instead.

| Computer | File |
|---|---|
| Linux, Intel or AMD | `craftwarden-linux-amd64` |
| Linux, ARM (such as a Raspberry Pi 4 or 5, 64-bit) | `craftwarden-linux-arm64` |
| Windows | `craftwarden-windows-amd64.exe` |
| Windows on ARM | `craftwarden-windows-arm64.exe` |
| Mac with Apple silicon | `craftwarden-macos-arm64` |
| Mac with Intel | `craftwarden-macos-amd64` |

Put it in a folder of its own inside your user folder. It keeps everything in a
folder named `data` beside where you start it. Rename the file to `craftwarden`
(`craftwarden.exe` on Windows), so that it matches the commands below.

To check the download, compare its SHA-256 with the release's `SHA256SUMS` file:
`sha256sum FILE` on Linux, `shasum -a 256 FILE` on Mac, `Get-FileHash FILE` in
PowerShell.

### Or build it yourself

You need [Git](https://git-scm.com/downloads) and [Go](https://go.dev/dl/) 1.26
or newer. Go 1.21 to 1.25 also works, as it fetches the newer one by itself; the
Go that some Linux systems come with is older than that.

On Linux or Mac:

```bash
git clone https://github.com/XoutDragon/CraftWarden.git
cd CraftWarden
go build -o craftwarden .
```

On Windows, in PowerShell:

```powershell
git clone https://github.com/XoutDragon/CraftWarden.git
cd CraftWarden
go build -o craftwarden.exe .
```

A program built this way leaves out the Discord bridge and the world map. To
have them offered on the Extensions tab, run these before `go build`:
`go run . plugin pack --quick --out bundled plugins/discord` and
`go run . plugin pack --quick --out bundled plugins/bluemap`.

## 3. Start it

Open a terminal in the folder with the program.

**Linux**

```bash
chmod +x craftwarden
./craftwarden
```

**Windows**, in PowerShell

```powershell
.\craftwarden.exe
```

The downloads are not code signed, so Windows may show "Windows protected your
PC". Choose **More info**, then **Run anyway**.

**Mac**

```bash
chmod +x craftwarden
./craftwarden
```

macOS says it cannot check a downloaded program for malicious software. Open
**System Settings > Privacy & Security**, choose **Open Anyway**, and run it
again. Or clear the download mark first with
`xattr -d com.apple.quarantine craftwarden`. A program you built yourself
doesn't have this mark.

Leave the terminal open. **Ctrl+C** saves the worlds, stops the servers and ends
CraftWarden. On Windows use Ctrl+C rather than closing the window, which gives
the servers only a few seconds.

## 4. Create your account

The first time, CraftWarden prints something like this:

```
CraftWarden is running at http://localhost:8080 (listening on 127.0.0.1:8080)
Create the first account here: http://localhost:8080/#setup=…
```

Open the second link and choose a name and a password of at least 10 characters.
This account is an admin. From then on, open <http://localhost:8080>.

- **"address already in use":** something else has port 8080. Start it with
  `-addr 127.0.0.1:8090` and open that port instead.
- **The computer has no screen,** such as a rented server: on your own computer
  run `ssh -L 8080:localhost:8080 you@server`, then open the link there.
- **Forgot the password:** stop CraftWarden and run
  `./craftwarden reset-password NAME`.

## 5. Create a Minecraft server

1. Choose **Create a server**.
2. Pick a type. **Paper** suits most groups and takes plugins. **Fabric**,
   **NeoForge** and **Forge** take mods. **Bedrock** is for phones, consoles and
   Windows players only.
3. Pick a Minecraft version and a memory limit, then **Create server**.
   CraftWarden downloads what it needs.
4. Press **Start** and read and accept Minecraft's EULA. The first start takes
   longest, because it makes the world.
5. In Minecraft on the same computer, choose **Multiplayer** and add
   `localhost`.

You can also start from a modpack or
[bring a server from another panel](README.md#good-to-know).

## 6. Let friends join

**In the same home:** they use your computer's address on the network, such as
`192.168.1.20`. If Windows or macOS asks whether Java may accept connections,
allow it. On Windows, allow private networks. On Linux with a firewall, open the
port, for example with `sudo ufw allow 25565/tcp`.

**Over the internet:** under **Settings**, open **Port forwarding** and press
**Open** beside the server. CraftWarden asks your router to let players through,
and shows the address to give your friends. If the router can't be asked, the
page lists the ports to enter in it by hand. If your provider shares one address
among customers (CGNAT), open ports can't work, and the page lists other ways.
CraftWarden opens no port until you ask for it.

Turn on the list of allowed players under **Players**, so that strangers who find
the address can't join.

Only the Minecraft port has to be open. **Don't forward the panel's port, 8080,
as it is.** To reach the panel from other devices, read
[Open it from other devices](README.md#open-it-from-other-devices), which covers
HTTPS.

## 7. Keep it running

CraftWarden and its servers stop when you close the terminal, sign out or turn
the computer off, and a sleeping computer drops its players. CraftWarden does not
start the Minecraft servers again when it starts: press **Start** after a reboot.

**Linux, with systemd.** Save this as `/etc/systemd/system/craftwarden.service`,
with your own user name and folder:

```ini
[Unit]
Description=CraftWarden
Wants=network-online.target
After=network-online.target

[Service]
User=you
WorkingDirectory=/home/you/craftwarden
ExecStart=/home/you/craftwarden/craftwarden
Restart=on-failure
# Lets CraftWarden stop its servers itself, and gives them time to save.
KillMode=mixed
TimeoutStopSec=120

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now craftwarden
journalctl -u craftwarden        # shows the setup link the first time
```

**Windows and Mac.** There is no tested way yet to run it as a service. Leave it
open in a terminal, and turn off sleep while people play.

Set up a [backup plan](README.md#backup-plans) for worlds you care about, saved
to another disk or computer.

## 8. Update, move or remove it

- **Update:** stop CraftWarden, copy the `data` folder somewhere safe, replace
  the program with the new one and start it again. If you built it yourself, run
  `git pull` and `go build` again.
- **Move to another computer:** stop it, and copy the `data` folder beside the
  program there. Between different systems, such as Windows to Linux, move each
  world with a new server instead, as `data` also holds Java and server programs
  for the old one.
- **Remove:** stop it and delete the program and the `data` folder. **Your
  worlds, and backups on this computer, are in `data`.** If you made the systemd
  service, turn it off first with `sudo systemctl disable --now craftwarden`.

## What has been tested

CraftWarden is young, and nobody has used it for long on many different
computers. As of December 2026:

| Computer | What has been tried |
|---|---|
| Linux, Intel or AMD | The automated tests, and by hand with real servers |
| Windows, Intel or AMD | Early versions passed the automated tests on 25 December 2026, and test builds have been run by hand. The automated tests have not run on Windows since |
| Mac with Apple silicon | Early versions passed the automated tests on 25 December 2026. Nobody has used it by hand, and the tests have not run since |
| Linux on ARM, Windows on ARM, Mac with Intel | It builds. It has never been run |

Also untested:

- the systemd service above on a real computer; only the file itself was checked
- a real CurseForge modpack update
- port forwarding with a home router; it was tried only with a router program on
  Linux
- the world map with real Fabric, NeoForge and Forge servers, or on Windows and Mac
- single sign-on with the real Microsoft, Google and Infomaniak
- backups from or to Windows and Mac over SSH, and to a NAS

[Tell us](https://github.com/XoutDragon/CraftWarden/issues) what works and what
doesn't, with your system and the output of `craftwarden -version`. Remove
passwords and addresses from anything you paste.
