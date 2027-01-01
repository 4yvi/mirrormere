// Quality switch: true turns on 1080p.
const FULL_HD = true;

// The helper's name for Native Messaging, install.sh writes the same one.
export const HOST = 'ru.yvi4.mirrormere';

export const MEDIA = {
  ...(FULL_HD
    ? { width: 1920, height: 1080, codec: 'avc1.64002a', videoBitrate: 12_000_000 }
    : { width: 1280, height: 720, codec: 'avc1.640020', videoBitrate: 8_000_000 }),
  // 60 fps: a 24 fps film falls into an even 2 and 3 pattern, 30 and 60 fps videos divide exactly.
  frameRate: 60,
  // Capture with a margin: if asked for exactly 60, Chrome skips every third frame
  // for a couple of seconds after any animation on the page.
  captureRate: 120,
  // Video: frames go from the page into the Mac with a margin, for the TV they are encoded once more.
  grabBitrate: 25_000_000,
  sampleRate: 48_000,
  audioBitrate: 128_000,
};
