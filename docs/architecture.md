# Architecture

Mirrormere shows a video from a Chrome tab on a TV through the DLNA player that is built into the TV. Nothing is installed on the TV.

It was tried on one TV, a Samsung UE40MU6100, and only on macOS with Apple Silicon.

## Parts

```
Chrome                                          Mac                          TV
┌───────────────────────────────┐  Native   ┌──────────────┐  SOAP   ┌──────────────┐
│ background.js (service worker)├─Messaging─┤              ├────────►│              │
│ offscreen.js ── encoder.js    ├─WebSocket►│ Go helper    │  HTTP   │ DLNA player  │
│ grab.js, player.js (the page) │           │   └─ ffmpeg  │◄────────┤              │
└───────────────────────────────┘           └──────────────┘ MPEG-TS └──────────────┘
```

**The extension**, `ext/`, Manifest V3, no dependencies and no build step:

| File | Role |
| --- | --- |
| `background.js` | runs the show: the icon, tab capture, the helper, the order of the three ways |
| `offscreen.js` | holds the tab capture; while it lives, the Mac does not play the sound of the tab |
| `encoder.js` | a Worker that encodes picture and sound and sends them to the helper |
| `picture.js`, `cadence.js`, `tone.js` | fit a frame into 1920x1080, put frames on an even 60 per second, correct the brightness of a captured tab |
| `grab.js`, `video.js`, `timing.js` | take frames from the video on the page, decode them, keep the clocks together and count losses |
| `player.js` | follows pause and play in the player on the page |
| `stretch.js` | finds the main video, stretches it over the tab and puts it back |
| `site.js`, `requests.js` | access to sites and the search for the original stream |
| `options.*`, `tv.js` | the settings page and the chosen TV |
| `text.js`, `_locales/` | texts for the user |

**The helper**, `helper/`, one Go program. Chrome starts it for each show and for each search for TVs, and it ends with them:

| File | Role |
| --- | --- |
| `main.go`, `native.go` | messages from the extension and back |
| `session.go` | one show: turning the TV on, starting, pause, the end |
| `discover.go`, `network.go` | the search for TVs, Wake-on-LAN, the choice of the network |
| `dlna.go` | commands to the player of the TV |
| `ws.go`, `stream.go`, `ts.go`, `sps.go` | frames from the extension, packed into MPEG-TS for the TV |
| `source.go`, `playlist.go`, `proxy.go` | the original stream of a site: choosing the quality, ffmpeg and the proxy it goes through |
| `visits.go` | connections the TV takes the stream over |
| `reason.go` | reasons of failures as codes |

## A show from click to picture

1. A click on the icon. If no TV is chosen, the settings page opens. On a site without access Chrome asks for it. Then the tab is captured, and the Mac goes silent.
2. The helper starts, checks whether the player of the TV answers, and if not, sends Wake-on-LAN for up to 45 seconds and then waits 3 more minutes for the remote.
3. The ways are tried in order: Stream, Video, Tab. Each either starts or returns a reason, and then the next one begins without another click. On YouTube Stream is skipped.
4. The helper gives the TV an address on the Mac (`SetAVTransportURI`) and `Play`. The TV opens this address itself and takes the stream over plain HTTP.
5. The helper asks the player for its state about once a second. That is how it learns about Stop and Pause on the remote, the end of the video and a TV that was turned off.

## The path of a frame

### Stream

The TV gets the original video of the site, nothing is encoded again.

1. `site.js` collects addresses of playlists and segments from two places: requests of the sites the user gave access to (`webRequest`, only watching) and the list of requests the page itself keeps.
2. The helper loads the playlists and picks the variant the player plays now: by the address of its playlist, otherwise by the size of the frame. It has to be H.264 with AAC, up to 1080p60. If the TV cannot play that one, the best suitable one not above it is taken.
3. For each connection of the TV the helper runs ffmpeg with `-c copy`, and its MPEG-TS output goes to the TV.

Encrypted video, DASH and video that needs cookies are not taken: the next way begins.

### Video

Frames come from the `<video>` element, not from the screen.

1. `grab.js` takes every frame the page shows (`requestVideoFrameCallback`), makes a `VideoFrame` and encodes it as H.264 at up to 25 Mbit/s right on the page. HDR frames go through a canvas first.
2. Frames go through an extension port to `offscreen.js` and on to the Worker, past the service worker.
3. `video.js` decodes them. `timing.js` works out the shift between the clock of the page and our own.
4. From here on the path is the same as with Tab: `picture.js` draws the frame with bars into 1920x1080, `cadence.js` puts frames on an even grid, the encoder makes H.264 at 12 Mbit/s with a key frame every half a second.
5. The helper packs the frames into MPEG-TS and sends them to the TV.

If the video is protected, unreadable, in a frame of another site, or the page is too busy to give its frames, Tab takes over.

### Tab

1. `stretch.js` puts the main video into the largest 16:9 rectangle of the tab.
2. The tab is captured with up to one and a half times more pixels than the TV gets, up to 120 times a second.
3. `picture.js` cuts the video out, `tone.js` corrects its brightness, and the rest is as above.

### Sound and pause

In Video and Tab the sound comes from the capture of the tab as AAC. The count of audio samples is the main clock: it gives both the audio timestamps and the moments of video frames, so sound and picture do not drift apart.

These two ways are behind the page by about 4 seconds, most of which is the buffer of the TV. A pause on the page is therefore sent to the TV as a command, without waiting for the buffer to play out.

## Messages

The helper speaks Native Messaging: 4 bytes of length and JSON, in both directions.

To the helper:

| `type` | Meaning |
| --- | --- |
| `find` | find TVs; `tv.ip` limits it to one address |
| `start` | start a show: `tv`, and `site` if a stream was found |
| `pause`, `resume`, `stop` | control of the show |
| `stats`, `note` | lines for the log |

From the helper:

| `type` | Meaning |
| --- | --- |
| `found` | the answer to `find`: `tvs`, or `reasons` |
| `ready` | `port` and `token` of the WebSocket for frames |
| `needKey` | a key frame is needed |
| `tv` | something new about the chosen TV, for example its address |
| `status` | `state` of the show, with `reasons`, `position`, `quality`, `live`, `place` |

States: `waking`, `waiting`, `connecting`, `opening`, `playing`, `paused`, `resumed`, `fallback`, and at the end `stopped`, `ended`, `off` or `error`.

`reasons` is a list of `{ code, args }`, from the general to the particular. The translation is in `_locales` under the name of the code. The English text of an error goes only to the log.

A frame in the WebSocket is binary: a byte of type (1 video, 2 sound), a byte of flags (1 key frame), 8 bytes of time in microseconds, big-endian, and the data: H.264 in Annex B or AAC in ADTS.

## Security

**The search for TVs.** The helper sends an SSDP request and has to assume that anyone on the network may answer.

- The request goes only from private IPv4 addresses of ordinary interfaces. Point-to-point ones, which VPNs use, are skipped.
- An answer counts only if it comes from the same network, and its description address has to be plain HTTP at the very IP that answered. Redirects are not followed. The size of a description, the time and the number of answers are limited.
- The control address in the description has to be on the same IP.
- Names of devices are cut, cleaned of invisible characters and put on the page only as text.
- A known TV is recognized by its UDN. If something else answers at its address, the show does not start there. The UDN is not a secret: this protects from a mix-up, not from a device that copies it on purpose.

**The stream for the TV.** It is served on the address of the Mac in the home network, at a random path and only to the IP of the TV. It is not encrypted: these players take plain HTTP.

**Frames from the extension.** The WebSocket listens only on 127.0.0.1, accepts only the origin of this extension and a random token, and only one connection.

**The stream of a site.** Addresses come from a web page, so they must not lead inside.

- The helper and ffmpeg go to video servers only through code that checks the address on every connection, after the name is resolved: this Mac, private networks and networks of providers are refused. ffmpeg goes through a proxy on 127.0.0.1 that the helper runs for this. A redirect or a playlist cannot get around it.
- ffmpeg may open only network protocols and runs with an empty environment except for the proxy.
- Cookies and other headers of the site are not passed to the helper.
- In HLS, playlists for ffmpeg are served by that proxy, so their addresses are not in the process list. The address of a plain mp4 is.

**The log**, `~/Library/Logs/Mirrormere/helper.log`, can be read only by its owner. Addresses of videos are cut down to server names. Addresses of the home network are in it.

## Why the brightness label is changed

An H.264 stream can say which transfer function its values are meant for. The frames in Video and Tab are encoded from a canvas, and Chrome labels them as sRGB (`transfer_characteristics` 13), although the values are right for BT.709. The TV follows the label and shows the picture lighter than it should be.

So the helper parses the SPS in key frames and sets this one field to 1, BT.709. Everything else stays as it was. If the SPS has no such field or cannot be parsed, the stream is left alone and the log says so. The original video in Stream is not touched.

`tone.js` solves another problem: Chrome on a Mac draws video in a tab lighter, and that is already in the captured pixels. It is needed only for Tab.
