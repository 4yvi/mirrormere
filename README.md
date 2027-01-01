![Mirrormere: a click on the icon puts the video from the tab on the TV, the Mac stays silent and free for work](docs/screenshots/hero.gif)

<img src="docs/icons/idle.png" width="128" alt="">

# Mirrormere

[![CI](https://github.com/4yvi/mirrormere/actions/workflows/ci.yml/badge.svg)](https://github.com/4yvi/mirrormere/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A Chrome extension that plays the video from a tab on your TV, with sound, over your home network. Nothing is installed on the TV, and you go on working in other tabs. English | [Русский](README.ru.md)

> Early development. Tried on one TV, a Samsung UE40MU6100 (2017), from a Mac with Apple silicon. Other TVs with a DLNA player may work; [tell us](https://github.com/4yvi/mirrormere/issues) how it goes with yours.

## Features

- **One click**: the video fills the TV, 16:9, up to 1080p at an even 60 frames per second. The Mac goes silent.
- **You keep the Mac**: the show goes on while you work in other tabs and windows.
- **Three ways to show a video**, tried in order on their own. See [How it works](#how-it-works).
- **Pause from either side**: the player on the page, the remote of the TV or the icon.
- **Wakes the TV** over the network, if the TV allows it.
- **Finds your TV** and remembers it, even after its address changes.
- **No cloud, no accounts, no analytics.** The video goes from your Mac to your TV.

## The icon

| | State | A click |
| :---: | --- | --- |
| <img src="docs/icons/idle.png" width="56" alt="Ready"> | Ready | starts the show |
| <img src="docs/icons/connecting.png" width="56" alt="Connecting"> | Wakes the TV and connects | stops |
| <img src="docs/icons/playing.png" width="56" alt="Playing"> | The video is on the TV | stops |
| <img src="docs/icons/paused.png" width="56" alt="Paused"> | Paused | resumes |
| <img src="docs/icons/access.png" width="56" alt="Access"> | An answer about access to this site | starts the show |
| <img src="docs/icons/error.png" width="56" alt="Error"> | Something went wrong | tries again |

Hover over the icon to see what is happening, which way is used and why the earlier ones did not fit.

## Install

You need:

- a Mac with Apple silicon and Chrome 140 or later;
- a TV with a DLNA player in the same home network;
- for the Stream way, ffmpeg 7 or later: `brew install ffmpeg`. Without it the other two ways work.

1. Download the zip from [Releases](https://github.com/4yvi/mirrormere/releases/latest) and unpack it into a folder you will keep: Chrome loads the extension from there.
2. In Terminal, go to that folder and run:

   ```sh
   ./install.sh
   ```

   It installs a small helper that Chrome starts by itself during a show. An extension alone cannot talk to a TV.
3. Open `chrome://extensions`, turn on **Developer mode**, click **Load unpacked** and choose the `ext` folder.
4. Pin the icon to the toolbar.

To build from source, install [Go](https://go.dev/dl/), clone the repository and do the same: `install.sh` builds the helper.

## Set up the TV

Turn the TV on and click the icon. The first time it opens the settings, where you choose the TV:

<img src="docs/screenshots/settings.png" width="620" alt="The settings page with two TVs found">

If the list is empty:

- check that the TV and the Mac are in the same network, not in a guest one;
- allow Chrome in System Settings > Privacy & Security > Local Network;
- type the address of the TV by hand, it is in the network settings of the TV.

To let Mirrormere turn the TV on, allow turning on over the network in the TV. On Samsung TVs look in the network settings for an item like Power On with Mobile; the menus of models differ.

## Use

1. Start a video on the page.
2. Click the icon. On a new site Chrome asks for access: allow it to try Stream, or refuse, and the other ways are tried.
3. If the hint says to reload the page, reload it, start the video and click again.

The picture appears on the TV after about 5 seconds, and in Video and Tab it stays 4–5 seconds behind the page. That is the buffer the TV fills by itself. Mirrormere is for watching, not for games or for a second screen.

## How it works

| Way | What the TV gets | When it fits |
| --- | --- | --- |
| **1. Stream** | the original video of the site, not encoded again | HLS or mp4 in H.264 and AAC, up to 1080p60, no protection or sign-in |
| **2. Video** | frames taken straight from the player on the page, in the quality it plays | most players, YouTube included |
| **3. Tab** | the tab itself, with the video stretched over it | almost everything else, the picture is softer |

```mermaid
flowchart LR
  subgraph Chrome
    P[Video on the page] --> E[Mirrormere extension]
  end
  subgraph Mac
    E -- frames or the address of the stream --> H[Helper]
  end
  H -- MPEG-TS over Wi-Fi --> T[DLNA player of the TV]
  H -- play, pause, stop --> T
```

The quality is the one chosen in the player. Players are found without special code for each; Video.js, Plyr, ArtPlayer and PlayerJS were checked on test pages.

More in [docs/architecture.md](docs/architecture.md).

## What does not work

- **Protected video (DRM)**: Netflix and the like. Mirrormere does not get around protection.
- **Subtitles drawn by the player** over the video do not reach the TV. Those that are part of the picture do.
- **4K and HDR**: the TV gets at most 1080p, HDR is converted to ordinary brightness.
- **A busy page** loses frames in Video. If that lasts, Tab takes over.
- **Players from another site inside the page** may need access to that site too: right-click the icon.
- **Windows, Linux and Macs with Intel** are not supported yet.

## Privacy

Mirrormere sends nothing to its author or to any service. The helper talks to your TV and, in Stream, to the servers of the video you are watching. The stream is given only to the address of your TV. Cookies of sites are not passed to the helper.

Access is asked for one site at a time, and you can take it back in `chrome://extensions` > Details > Site access. The log is on your Mac, in `~/Library/Logs/Mirrormere/helper.log`, and holds server names and addresses of your home network: look through it before you attach it to an issue.

## If something goes wrong

- **The error icon**: hover over it to read the reason.
- **The TV does not wake up**: turn it on with the remote, Mirrormere waits about 3 minutes.
- **"Helper not installed"**: run `./install.sh` again.
- **The TV shows nothing**: if macOS asks about local network or incoming connections for Chrome or `mirrormere-helper`, allow both.

## Remove

Run `./uninstall.sh` and remove the extension in `chrome://extensions`.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). The most useful report now is a TV model with what worked and what did not.

## Author

<img src="docs/author.gif" width="113" align="left" alt="">

Mirrormere is made by **Alexey Trofimov**. The name is the lake from The Lord of the Rings that shows stars in its water even by day.

[4yvi.ru](https://4yvi.ru) · [Other projects](https://github.com/4yvi?tab=repositories) · [Report a bug](https://github.com/4yvi/mirrormere/issues)

<br clear="left">

## License

[MIT](LICENSE). Licenses of third-party components are in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md). The animation at the top is an illustration with frames of [Big Buck Bunny](https://peach.blender.org), © Blender Foundation, [CC BY 3.0](https://creativecommons.org/licenses/by/3.0/).
