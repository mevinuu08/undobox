This version fixes weak points found in a hard second look at 0.1.0. Some of them could lose a file, so please update.

**Protection no longer stops silently**

- One stuck or very busy folder no longer stops the saving of your other folders.
- UndoBox asks whether to start by itself after a restart, and says so when the background check is off.
- If you update or move the program, the background check, the start at login and the Claude Code hook follow, or UndoBox tells you what is wrong.
- A protected folder that you moved or renamed can keep its history: **I moved or renamed it**.

**Undo gets more cases right**

- A Claude Code step that you refused no longer hides what the next step did.
- If an agent deletes a file and you make an equal one elsewhere, undo brings the first back and leaves yours alone.
- Files with two names (hard links) are now undone completely.
- After a crash during `undobox run`, everything the agent did until then is still known as its work.

**Saved copies last as they should**

- Tidying up never removes the last copy of a file that was deleted.
- When space runs out, old copies make room for new files. Before, new files could stay unsaved.
- A computer clock that is wrong for a moment no longer upsets the clean-up.
- On Windows, copying out an old state while old copies were being tidied up could hang. Fixed.

It is also faster with weeks of history, with very many equal files, and with files that are too big to fit.

| Your computer | Download |
|---|---|
| Windows 10 or 11 | `undobox-0.2.0-windows-x64.zip` |
| Mac (macOS 12 or newer, Apple or Intel chip) | `undobox-0.2.0-mac.zip` |
| Linux (Ubuntu 22.04, Debian 12 or newer) | `undobox-0.2.0-linux-x64.tar.gz` |
| Linux on ARM | `undobox-0.2.0-linux-arm64.tar.gz` |

**You have 0.1.0?** [How to update](https://github.com/mevinuu08/undobox#update). Your saved copies stay.

**Windows and Mac warn you the first time**, because Microsoft and Apple have not checked this app. Windows: **More info**, then **Run anyway**. Mac: drag UndoBox to **Applications**, open it, close the warning, then choose **Open Anyway** in **System Settings > Privacy & Security**. [All steps](https://github.com/mevinuu08/undobox#get-it)

**This is still an early version, so keep your normal backups.** Every download was unpacked and tried on a test machine: protect a folder, delete files, undo, compare. The Windows and Mac windows have not been used by hand yet, and nobody has tested a real power cut. Please read [what it cannot do](https://github.com/mevinuu08/undobox#what-it-cannot-do).
