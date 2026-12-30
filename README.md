<div align="center">

<img src="docs/icon.svg" width="104" alt="">

# UndoBox

**An undo button for AI agents**

If Claude Code, Codex, Cursor or any other agent deletes or breaks your files,<br>open UndoBox and press Undo.

[![Tests](https://github.com/mevinuu08/undobox/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/mevinuu08/undobox/actions/workflows/ci.yml)
[![Newest version](https://img.shields.io/github/v/release/mevinuu08/undobox?label=version&color=0a665a)](https://github.com/mevinuu08/undobox/releases/latest)
[![Works on Windows, Mac and Linux](https://img.shields.io/badge/works%20on-Windows%20%7C%20Mac%20%7C%20Linux-0a665a)](#get-it)
[![MIT licence](https://img.shields.io/badge/licence-MIT-0a665a)](LICENSE)

**[Download](https://github.com/mevinuu08/undobox/releases/latest)** &nbsp;·&nbsp; [Website](https://mevinuu08.github.io/undobox/) &nbsp;·&nbsp; [Use it](#use-it) &nbsp;·&nbsp; [What it cannot do](#what-it-cannot-do) &nbsp;·&nbsp; [How it works](#how-it-works)

<img src="docs/demo.gif" width="900" alt="An agent deleted 241 files. In UndoBox you press Undo, see the list of files that will come back, confirm, and they are back.">

<br>

</div>

Think of save points in a game. UndoBox saves your folder before the agent acts. If something goes wrong, you go back to the save point.

<table>
<tr>
<td width="50%" valign="top"><img src="docs/icons/any-agent.svg" width="40" alt=""><br><b>Any agent</b><br>UndoBox watches the folder, not the agent, so it also catches terminal commands like <code>rm -rf</code>.</td>
<td width="50%" valign="top"><img src="docs/icons/all-files.svg" width="40" alt=""><br><b>All files</b><br>Hidden files, files that git ignores (like <code>.env</code>), photos, and the <code>.git</code> folder itself. Your folder does not need to use git.</td>
</tr>
<tr>
<td width="50%" valign="top"><img src="docs/icons/preview.svg" width="40" alt=""><br><b>Always a preview</b><br>You see what will happen first, and can leave out files.</td>
<td width="50%" valign="top"><img src="docs/icons/your-edits.svg" width="40" alt=""><br><b>Your own edits are safe</b><br>Files that changed again after the agent finished are left alone unless you tick them.</td>
</tr>
<tr>
<td width="50%" valign="top"><img src="docs/icons/undo-undo.svg" width="40" alt=""><br><b>Undo can be undone</b><br>Changed your mind? Go forward again the same way.</td>
<td width="50%" valign="top"><img src="docs/icons/private.svg" width="40" alt=""><br><b>Private</b><br>Everything stays on your computer. No account, no tracking, and UndoBox never goes online.</td>
</tr>
</table>

> [!IMPORTANT]
> **This is an early version, so keep your normal backups.** All automated tests pass on Windows, Mac and Linux, on test machines at GitHub. On Windows and Mac a test also clicks through the whole window with a real mouse. But people have only used it on Linux so far.

## Get it

**The easy way is one line in the terminal.** It installs UndoBox for you only, asks for no password, checks the download, and there is usually no warning to click away. The same line updates it later.

Windows, in PowerShell:

```powershell
irm https://mevinuu08.github.io/undobox/install.ps1 | iex
```

Mac and Linux:

```sh
curl -fsSL https://mevinuu08.github.io/undobox/install.sh | sh
```

You can read [both](site/install.ps1) [scripts](site/install.sh) first. They are short.

**Or [download the newest version](https://github.com/mevinuu08/undobox/releases/latest) and do it by hand:**

| Your computer | File | Then |
|---|---|---|
| **Windows** 10 or 11 | `undobox-…-windows-x64.zip` | Unpack it to a folder that can stay there, such as `Documents\UndoBox`. Open `UndoBoxApp`. |
| **Mac**, macOS 12 or newer, any chip | `undobox-…-mac.zip` | Unpack it and drag **UndoBox** to **Applications** before you open it. |
| **Linux**, Ubuntu 22.04, Debian 12 or newer | `undobox-…-linux-x64.tar.gz` (`arm64` for ARM) | Unpack it and run `./install.sh` inside it. |

**By hand, Windows and Mac will warn you the first time.** Microsoft and Apple have not checked this app, so they do not know it.

- Windows: choose **More info**, then **Run anyway**.
- Mac: close the warning, open **System Settings > Privacy & Security**, scroll down and choose **Open Anyway**.

If you would rather not trust a ready-made file, you can build it yourself (see **Build it yourself** below). `SHA256SUMS.txt` on the download page lets you check that a file arrived unchanged.

### Update

UndoBox never goes online, so it cannot tell you about a new version. Look at the [download page](https://github.com/mevinuu08/undobox/releases) now and then. Your saved copies and settings stay.

Run the line above again and open UndoBox once. Or by hand:

- **Windows:** unpack the new version to a new folder, open it once, then delete the old folder.
- **Mac:** close UndoBox, drag the new one to **Applications**, choose **Replace**, and open it once.
- **Linux:** unpack it and run `./install.sh` again.

The new version takes over the background check, the start at login and the Claude Code hook.

<details>
<summary><b>Build it yourself</b></summary>

You need [Go](https://go.dev/dl/) 1.26 or newer. On Linux you also need a C compiler and `libgtk-3-dev libwebkit2gtk-4.1-dev`, and on a Mac Apple's command line tools.

```bash
./scripts/package.sh
```

The result is in the `dist` folder.

</details>

## Use it

1. Open UndoBox and choose **Protect a folder**. Pick the folder your agent works in.
2. Work as usual. UndoBox looks for changes every few seconds.
3. Something went wrong? Open UndoBox. The agent's last change is already chosen. Press **Undo**, look at the list, and confirm.

<div align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/preview-dark.png">
  <img src="docs/preview-light.png" width="800" alt="The list before an undo: 243 items will be undone, and one that may be your own edit is kept">
</picture>
<br><br>
</div>

When you protect a folder, UndoBox asks whether to start by itself when you log in. If you say no, the background check is off after a restart of your computer, and the bottom left of the window says so. You can change this in the settings there.

**You moved or renamed a protected folder?** Open UndoBox, choose the folder, and press **I moved or renamed it** (or run `undobox moved OLD NEW`). Its history goes on in the new place. Until then the new place is not protected.

### Better protection

The background check can miss a file that was made and destroyed within the same few seconds. It also cannot tell the agent's changes from yours. After a very large change it also rests longer (five minutes at most, and the window says so). These two ways are better, because UndoBox then saves right before the agent acts and knows which changes came from it:

- **Claude Code:** in the settings, turn on **Save before every Claude Code step** (or run `undobox hook install`). This only covers your protected folders. If Claude Code edits a file somewhere else, UndoBox says that it is not protected.
- **Any agent you start from a terminal:** put `undobox run --` in front of it:

```bash
undobox run -- codex
```

### In the terminal

| Command | What it does |
|---|---|
| `undobox protect` | protect this folder |
| `undobox run -- claude` | save, then run an agent |
| `undobox list` | show what changed, newest first |
| `undobox undo` | undo the newest agent change (asks first) |
| `undobox undo 12 --only photos` | undo only one file or folder |
| `undobox undo 12 --to ../old` | put a copy of the old state somewhere else |
| `undobox status` | what is protected, and what is **not** |
| `undobox check` | test all saved copies; damaged ones are saved again if the file is still there |

`undobox help` shows the rest.

These commands need `undobox` in your terminal. Linux has it after `install.sh`. On Windows it is `undobox.exe` in the unpacked folder. On a Mac it is `/Applications/UndoBox.app/Contents/MacOS/undobox`.

## What it cannot do

Please read this part.

- **Only files, only in protected folders.** It cannot take back sent emails, pushed code, online databases, or anything outside the folder. A local database file is saved like any other file, but if a program was writing to it at that moment, the copy may be incomplete.
- **It cannot tell who typed.** Edits you make in the folder *while* an agent is working count as the agent's. They show up in the preview, so look there before you confirm. The other way round, a command that an agent leaves running in the background is not known as the agent's work. Its changes are saved, but shown as made by "you or another program".
- **It is not a backup.** Saved copies are on the same computer. If the disk breaks, they are gone too.
- **An agent could delete the saved copies.** It runs with your user account, so nothing on the computer can fully stop it. UndoBox keeps the copies outside your folder and makes them read-only, so an accidental `rm -rf` fails. That does not stop a program that tries on purpose.
- **Saved copies are not encrypted.** They contain everything in the folder, passwords too. Only your user account can read them.
- **Some files are not saved.** Files over 1 GB, online-only files (OneDrive, iCloud), files you have no permission to read, and special files such as pipes. UndoBox tells you which ones, and never deletes something it could not save first.
- **There is a space limit.** 20 GB per folder and 30 days by default. The last 24 hours are never thrown away to make room. Of what the background check saved more than an hour ago, one version per ten minutes is kept, but never without the last copy of a file that was then deleted. If space runs out, new files are not saved, and UndoBox says so.

<details>
<summary><b>Six smaller limits: file details, access lists, Windows, unplugged drives and more</b></summary>

- **Some details are not restored:** the owner of a file, extended attributes, access lists, Mac tags, hard links (they come back as separate files), the "runs as its owner" mark on programs that belong to someone else and folder dates. If an agent locked files away and you undo that, undoing the undo does not lock them again. On Windows, only the read-only mark is restored, not detailed permissions.
- **Access lists make a difference.** If you use them (`setfacl`) to hide a file from its own group, that group may read the file after an undo.
- **Some programs change files without the system noticing the time.** This is rare (writable memory maps). `undobox check` makes the next save read every file again.
- **On Windows**, a change that keeps both the size and the date of a file is not noticed. Links need Developer Mode. Files that another program has open cannot be replaced; UndoBox lists them.
- **Unplugged drives.** If the folder is on a drive that is not connected, it can look as if everything was deleted. Connect the drive before you press Undo.
- **You cannot protect your whole home folder or disk.** Choose the folder your agent works in.

</details>

## Speed and space

Measured on a small 4-core ARM Linux server with a slow disk (about 100 MB per second), with 48,000 files (321 MB). Middle value of three runs:

| With 48,000 files | Time or space |
|---|---|
| First save | 6.9 seconds (1.5 if the files were just used) |
| Save when nothing changed | 0.2 seconds |
| Save after one new file | 0.2 seconds |
| Undo after **everything** was deleted | 5.0 seconds |
| Space for the saved copy | 196 MB, 61% of the folder |

On GitHub's test machines, undoing the same deletion took 49 seconds on Windows and 14 seconds on a Mac. A plain copy of the folder took 60 and 30 seconds there. Most of that time goes into making sure the files are really on the disk.

Every restored file matched the original.

Run it yourself: `go run ./scripts/measure`

On disks that can share data between copies (Mac APFS, Linux Btrfs and XFS, Windows Dev Drive), files over 256 KB take no extra space until they change. On other disks UndoBox keeps each different file once and compresses what can be compressed.

## How it differs from other tools

<details>
<summary><b>Compare UndoBox with six others</b></summary>

These all exist and are worth a look. Checked in December 2026, from their own documentation:

| | Works with | Catches terminal commands | Files git ignores | Systems | Window |
|---|---|---|---|---|---|
| **UndoBox** | any agent | yes | yes | Linux, Windows, Mac | yes |
| [agent-undo](https://github.com/peaktwilight/agent-undo) | any agent | it watches writes; deletes are not mentioned | no | Mac, Linux; Windows partly | no |
| [oops](https://github.com/Arshadk07/oops-agent) | agents with hooks | yes | only if you add them | Linux, Mac; Windows experimental | no |
| [opendot](https://github.com/vedaant00/opendot) | only its own agent | yes | skips some folders by default | not stated | no |
| [YoloFS](https://github.com/YoloFS/YoloFS) | any command | yes | not stated | Linux with a kernel module; others in a virtual machine | no |
| Claude Code `/rewind` | Claude Code | no, unless Claude also edited the file | not stated | not stated | no |
| Copilot CLI `/rewind` | Copilot CLI | not stated | not stated | not stated | no |

YoloFS is stronger in one way: changes do not reach your real files until you accept them. UndoBox is simpler to install and lets the agent work normally.

No code from these projects is used.

</details>

## How it works

- A save lists the folder and reads only files whose size, date or change time is different from last time. Contents are stored once each, named by their SHA-256 hash.
- A save counts only after everything is safely on the disk. If the computer stops halfway, the older saves are untouched.
- Before an undo, the folder is saved again. The undo then writes down its plan. Each file is written next to the old one, checked against its hash, and swapped in as one step. If an undo is interrupted, UndoBox offers to finish it or to put things back.
- Undo cannot follow links out of the folder, even if an agent plants one.

<details>
<summary><b>The code and the tests</b></summary>

The code: `internal/core` is the engine, `internal/agent` holds the background check, the wrapper and the Claude Code hook, `cmd/undobox` is the command and `cmd/undobox-app` the window. It is written in [Go](https://go.dev) because that gives one small program without anything to install beside it, for all three systems. The window uses the web view your system already has, through [Wails](https://wails.io), so the whole download is about 5 MB.

```bash
go test ./internal/...
```

A script plays the rogue agent: it deletes, overwrites, renames, locks and replaces files with shell commands. The tests then compare every file's hash, permissions and date with the original. Others kill UndoBox in the middle of saves and undos, edit files after the agent, damage a saved copy, plant links that lead outside, and swap folders for links at the worst moment. Random file histories are played back and compared, and hundreds of thousands of damaged store files are fed in. `scripts/test-cow.sh` repeats the main tests on a real Btrfs disk, and on XFS where the system supports it. All tests use temporary folders.

</details>

## Remove it

`undobox hook remove`, `undobox login off`, `undobox background off`, then delete the program. The one-line install puts it in `%LocalAppData%\Programs\UndoBox` and the Start menu (Windows), in Applications and `~/.local/bin/undobox` (Mac), or in `~/.local/bin` and the app menu (Linux). The saved copies are in `~/.local/share/undobox` (Linux), `~/Library/Application Support/UndoBox` (Mac) or `%LocalAppData%\UndoBox` (Windows). They are read-only, so use `undobox forget FOLDER` first.

## Licence

[MIT](LICENSE). Libraries: [THIRD-PARTY.md](THIRD-PARTY.md).
