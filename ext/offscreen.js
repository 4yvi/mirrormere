// Holds the capture of the tab. While it lives, Chrome does not play the tab's sound on the Mac and does not stop
// the video in the background. Encoding and sending are in encoder.js: Worker timers do not slow down in the background.

let background;
let page = null; // connection to the script that takes frames from the video on the page (grab.js)
let player = null; // connection to the script that follows pauses in the player (player.js)
let media;
let area = null; // where the video is in the tab, the answer of videoArea from stretch.js
let tab = false; // we show the captured tab, not the frames of the video
let capturing;
let stream;
let audio;
let encoder;
let encoding = false; // the encoder has accepted start

// The service worker itself listens to nothing, so frames from the page come only here.
chrome.runtime.onConnect.addListener((port) => {
  if (port.name === 'background') listenBackground(port);
  if (port.name === 'grab') listenPage(port);
  if (port.name === 'player') listenPlayer(port);
});

function listenBackground(port) {
  background = port;
  background.onMessage.addListener((m) => {
    if (m.type === 'capture') {
      media = m.media;
      capturing = capture(m.streamId).catch((e) => report({ code: 'tabCapture', args: [e.message] }));
    }
    if (m.type === 'encode') {
      capturing.then(() => encode(m)).catch((e) => report({ code: 'encoding', args: [e.message] }));
    }
    if (m.type === 'area') {
      area = m.area;
      encoder?.postMessage(m);
    }
    if (m.type === 'tab') {
      tab = true;
      leavePage();
      if (encoding) sendTab();
    }
    if (m.type === 'needKey') encoder?.postMessage(m);
  });
  // The service worker crashed: let the tab go so that the sound comes back.
  background.onDisconnect.addListener(release);
}

function listenPage(port) {
  leavePage(); // one grabber per tab
  if (tab || !background) return port.disconnect();
  page = port;
  page.onMessage.addListener((m) => {
    if (page !== port) return;
    if (m.type === 'frame' && encoding) encoder.postMessage(m);
    if (m.type === 'refused') {
      page = null;
      background.postMessage({ type: 'lost', reason: m.reason });
    }
  });
  page.onDisconnect.addListener(() => {
    if (page !== port) return;
    page = null;
    background.postMessage({ type: 'lost', reason: { code: 'pageLeft' }, left: true });
  });
  if (encoding) askPageKey();
}

function listenPlayer(port) {
  player?.disconnect();
  player = port;
  port.onMessage.addListener(({ playing }) => background?.postMessage({ type: 'player', playing }));
  port.onDisconnect.addListener(() => {
    if (player === port) player = null;
  });
}

// Without the connection the script on the page cleans up after itself.
function leavePage() {
  const port = page;
  page = null;
  port?.disconnect();
}

function askPageKey() {
  page?.postMessage({ type: 'needKey' });
}

async function capture(streamId) {
  const source = { chromeMediaSource: 'tab', chromeMediaSourceId: streamId };
  stream = await navigator.mediaDevices.getUserMedia({
    audio: { mandatory: source },
    video: {
      mandatory: {
        ...source,
        maxWidth: media.captureWidth,
        maxHeight: media.captureHeight,
        maxFrameRate: media.captureRate,
      },
    },
  });
  for (const track of stream.getTracks()) {
    track.addEventListener('ended', () => {
      release();
      background.postMessage({ type: 'ended' });
    });
  }
}

async function encode({ port, token }) {
  if (!stream || encoder) return;
  encoder = new Worker('encoder.js', { type: 'module' });
  encoder.onmessage = ({ data }) => {
    if (data.type === 'error') report(data.reason);
    else if (data.type === 'needKey') askPageKey();
    else background.postMessage(data);
  };
  encoder.onerror = (e) => report({ code: 'encoding', args: [e.message] });

  // sinkId none: the audio clock does not depend on the Mac's headphones and speakers.
  audio = new AudioContext({ sampleRate: media.sampleRate, sinkId: { type: 'none' } });
  await audio.audioWorklet.addModule('pcm-worklet.js');
  const tap = new AudioWorkletNode(audio, 'pcm-tap', {
    channelCount: 2,
    channelCountMode: 'explicit',
    outputChannelCount: [2],
  });
  audio.createMediaStreamSource(new MediaStream(stream.getAudioTracks())).connect(tap).connect(audio.destination);
  await audio.resume();

  const url = `ws://127.0.0.1:${port}/?token=${token}`;
  encoder.postMessage({ type: 'start', media, url, pcm: tap.port }, [tap.port]);
  encoding = true;
  if (tab) sendTab();
  else askPageKey();
}

function sendTab() {
  const frames = new MediaStreamTrackProcessor({ track: stream.getVideoTracks()[0], maxBufferSize: 4 }).readable;
  encoder.postMessage({ type: 'tab', area, frames }, [frames]);
}

function report(reason) {
  release();
  background.postMessage({ type: 'error', reason });
}

function release() {
  leavePage();
  player?.disconnect();
  player = null;
  encoder?.terminate();
  stream?.getTracks().forEach((t) => t.stop());
  audio?.close();
  encoder = stream = audio = undefined;
  encoding = false;
}
