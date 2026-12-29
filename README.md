# Gloop

**The little jelly that finds out why your PC is slow.**

**[Download for Windows](https://github.com/Akshay-V6/Gloop/releases/latest/download/Gloop.exe)** (64-bit Windows 10 or 11, under 4 MB, nothing to install)

Your PC lagged a minute ago. Task Manager can only tell you about now. Gloop remembers the last hour, so you can go back and see what caused it, then close the apps that hold memory for nothing. Nothing closes until you say yes.

![Gloop looking back at a moment when memory was 94% full, with the apps that filled it and the ones worth closing](docs/screenshot.png)

*Shown with the made-up apps from the demo.*

It lives next to the clock. It's made for weak PCs. One small file for 64-bit Windows 10 and 11, with nothing to install and no account, and nothing leaves your PC.

## Use it

[Download `Gloop.exe`](https://github.com/Akshay-V6/Gloop/releases/latest) and open it. A small jelly appears next to the clock and fills up as your memory does. Windows may tuck it behind the **^** arrow, so drag it out to keep it in view. Windows may also warn about an unknown publisher, because the app isn't signed.

![The panel that opens from the taskbar](docs/panel.png)

- **Click the jelly** for the panel: what's going on, and what's worth closing. Click anywhere else and it goes away.
- **It turns red** while something is slowing your PC down. If it lasts, you get one notification, at most every half hour.
- **See the last hour** opens in its own window. Click a slow moment, or anywhere on the chart, to see what caused it.
- **It's slow now** marks a moment yourself, for when the numbers look fine but it didn't feel fine.
- **Right-click it** to start it with Windows, turn off notifications, or quit.

The first suggestions take about 30 seconds. To look around with made-up apps, run `Gloop.exe --demo`.

## What counts as worth closing

Being big is never enough. An app you're using is allowed to be big.

| Suggested when | Limits |
|---|---|
| It sits in the background doing nothing | No window, 2% of your memory or 150 MB, and under 1% of a processor core since it started. If it was busy earlier, idle for 5 minutes instead |
| It's open but forgotten | Not used for 30 minutes, idle, 5% of your memory or 400 MB |
| Its memory keeps climbing | Up 15%, and by 4% of your memory or 300 MB, in about 10 minutes, rising steadily |

Where there are two sizes, the smaller one counts: 60 MB matters on a PC with 2 GB, and doesn't on one with 32.

If plenty of memory is free, it says that closing apps won't help.

## How closing stays safe

1. **It asks every time.** Each yes becomes a permit for the exact processes you were shown. It works once and runs out after two minutes.
2. **It asks the app nicely first**, the same as clicking the X, so the app can offer to save. Forcing an app to stop is always a separate question.
3. **It checks it has the right process.** Windows reuses process numbers, so each one is matched by number and start time, on the same handle that closes it.
4. **It refuses to touch** Windows, services, other people's apps, virtual machines, and anything it can't identify.
5. **Nothing outside can reach it.** It has no server and never goes online.

## How it works

```mermaid
flowchart LR
    W[Windows] -->|every 2 seconds| G[Group processes into apps]
    G --> H[One hour of history]
    H --> D[Explain a moment]
    G --> S[Suggest apps to close]
    S --> A{You say yes?}
    A -->|permit| C[Check again, then close]
    C --> W
```

| Folder | Job |
|---|---|
| `tray_windows.go` | The jelly's icon, its menu and notifications |
| `flyout_windows.go`, `full_windows.go` | The panel and the full window |
| `paint_windows.go` | Shapes, springs and the jelly, drawn with what Windows already has |
| `internal/proc` | Reads and closes processes by calling Windows directly |
| `internal/watch` | History, explanations, suggestions and permits |
| `internal/demo` | A made-up PC |

**Decisions and trade-offs**

- **Go with no libraries.** The result is one small file. The cost is describing Windows' own data structures by hand.
- **One system call for every process**, instead of opening each one. A tool about slowness shouldn't cause any.
- **Hand-drawn windows instead of Electron**, which would use more memory than many of the apps it suggests closing. The cost is doing layout, focus and scrolling by hand.
- **It only moves when something changes.** The bounce is a handful of springs that stop their own clock when they settle. They don't run while the PC is struggling, or if you've turned animations off in Windows.
- **History stays in memory.** It's private and simple, but it's gone when you quit.

## Limits

- It doesn't measure the graphics card, internet or temperature, and says so when nothing else explains the lag.
- Each app's disk figure is everything it reads and writes, which can include some network traffic.
- It can't tell whether an app is playing sound, so a very light music player could be suggested.
- The slowness limits in `internal/watch/diagnose.go` are sensible guesses, not measurements.

## Build it

With [Go](https://go.dev/dl/) 1.24 or newer:

```
go test ./...
go build -trimpath -ldflags "-H=windowsgui" -o Gloop.exe .
```

The icon and file details are in `gloop.rc`. After changing them, run `windres gloop.rc -O coff -o rsrc_windows_amd64.syso`.

## License

[MIT](LICENSE)

## Credits

Built with help from [Claude](https://claude.ai).
