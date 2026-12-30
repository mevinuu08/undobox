A small update after trying the real window on Windows and Mac.

- **Windows:** opening UndoBox while it is already open now brings its window to the front. Before, it stayed hidden behind your other windows, as if nothing had happened.
- While you choose a folder, UndoBox no longer says that it is already saving it.
- **Installing is now one line.** It also updates an older version, and your saved copies stay:

Windows, in PowerShell:

```powershell
irm https://mevinuu08.github.io/undobox/install.ps1 | iex
```

Mac and Linux:

```sh
curl -fsSL https://mevinuu08.github.io/undobox/install.sh | sh
```

Or download a file below:

| Your computer | Download |
|---|---|
| Windows 10 or 11 | `undobox-0.2.1-windows-x64.zip` |
| Mac (macOS 12 or newer, Apple or Intel chip) | `undobox-0.2.1-mac.zip` |
| Linux (Ubuntu 22.04, Debian 12 or newer) | `undobox-0.2.1-linux-x64.tar.gz` |
| Linux on ARM | `undobox-0.2.1-linux-arm64.tar.gz` |

**If you download a file yourself, Windows and Mac warn you the first time**, because Microsoft and Apple have not checked this app. Windows: **More info**, then **Run anyway**. Mac: drag UndoBox to **Applications**, open it, close the warning, then choose **Open Anyway** in **System Settings > Privacy & Security**. [All steps](https://github.com/mevinuu08/undobox#get-it)

**This is still an early version, so keep your normal backups.** A program with a real mouse went through the whole window on Windows and Mac: protect a folder, delete files, undo, compare. People have only used it on Linux so far, and nobody has tested a real power cut. Please read [what it cannot do](https://github.com/mevinuu08/undobox#what-it-cannot-do).
