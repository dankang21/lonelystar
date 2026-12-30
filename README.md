# LonelyStar

LonelyStar is a package for Synology DSM 7 that runs Chromium in a window on the DSM desktop. The NAS opens the web pages, and your own browser only receives the picture. It is made for simple web browsing.

- It opens no new port. It uses DSM's address and login, and only DSM administrators can use it.
- It is about 1,700 lines of Go, using only the standard library, and two UI files. None of this code sends information anywhere.
- Chromium, its libraries, the fonts and the Go compiler are Debian's own builds, from its signed package repository and its official Docker image.

It was made for the DS918+ (x86_64, DSM 7) and works there. Other models have not been tested.

## Before you install

**Chromium runs without its sandbox**, because DSM's kernel lacks the features it needs. If a malicious page exploits a bug in Chromium, it can run code on your NAS right away. That code has the rights of this package, which are enough to take over the DSM session of the administrator who uses the window, and with it the whole NAS. So please:

- Only open sites you trust.
- Keep the package up to date. Once a build is 45 days old, the window says "update needed" in red at the top right.

## Install and update

1. Download the `.spk` file from [Releases](https://github.com/dankang21/lonelystar/releases/latest), or build it yourself as described below.
2. In DSM, open **Package Center → Manual Install** and choose the file. Accept the warning that the package is not signed.
3. Reload the browser tab that shows DSM, and open **Chromium** from the main menu.

To update, install a newer file in the same way. Your cookies are kept. Uninstalling the package deletes the cookies and history.

## Good to know

- Not supported: sound, downloads, uploads, the PDF viewer, the right-click menu and date pickers. Videos are choppy.
- Only one window can use the browser at a time, with up to 8 tabs. Tabs that a page opens by itself stay in the background.
- Chromium stops 5 minutes after you close the window, and its tabs are gone then.
- If the window stays open without input for 10 minutes, the picture freezes until you move the mouse. After 5 more minutes, Chromium stops here too. When you come back, only the page you saw last opens again.
- An empty tab takes about 200 MB of memory. Most pages add 20 to 200 MB, and news sites full of ads 300 MB or more.
- On high-resolution screens, the **HD** button makes text sharp. The NAS has to work harder for it. The button restarts Chromium, so only the current page stays open.
- The browser runs on the NAS, so it can also open devices in your home network, such as the router. Chromium stops internet sites from loading anything from there, but they can still open such an address in a tab.
- If something goes wrong, look at `daemon.log` and `chromium.log` in `/var/packages/LonelyStar/var/`.

## Build

You need an x86_64 PC with Docker. The script downloads the current version of Chromium and writes `dist/LonelyStar.spk`, which is about 160 MB.

```sh
./build.sh
```

## How it works

```
DSM window (ui/app.js) → ui/index.html → api.cgi → unix socket → daemon → DevTools pipe → Chromium
```

| File | What it does |
| --- | --- |
| `ui/index.html` | Everything inside the window: sends mouse and keyboard input, draws the picture |
| `src/main.go` | Entry point and CGI program, which hands requests to the daemon |
| `src/login.go` | Checks the DSM login and that the user is an administrator |
| `src/daemon.go` | Handles requests, decides when Chromium starts and stops |
| `src/browser.go` | Runs Chromium |
| `src/devtools.go` | Exchanges commands and events with Chromium over the DevTools pipe |
| `src/tabs.go`, `src/screen.go`, `src/input.go` | Tabs and dialogs, the picture, the input |
| `spk/`, `Dockerfile`, `build.sh` | Build the package |

## License

LonelyStar is available under the [MIT License](LICENSE).

The package also contains Chromium, libraries and fonts from Debian, which have their own licenses. Their copyright files and the addresses of their source code are in `chromium/licenses/` inside the package.

This is a personal project. It is not affiliated with Synology or Google.
