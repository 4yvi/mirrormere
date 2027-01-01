# Changelog

All notable changes are documented here. Format: [Keep a Changelog](https://keepachangelog.com/), versioning: [SemVer](https://semver.org/).

## [Unreleased]

## [0.4.1] - 2027-01-01

### Added
- The license and the files of an open source project, a description of how it works, checks on GitHub and a release with a ready helper for Apple Silicon.
- `install.sh` installs the ready helper from a release, so Go is not needed for that. Without `vendor/ffmpeg` it takes ffmpeg 7 or newer from `PATH`, and keeps the one installed before if there is no other.

### Changed
- The code, the log of the helper and the messages of the install scripts are in English.

### Fixed
- When the Mac is not connected to any home network, a show ends with an error at once instead of after 45 seconds.

## [0.4.0] - 2027-01-01

### Added
- The name Mirrormere. Before it was called tv-cast; `install.sh` removes the helper of that version.
- A settings page: it finds the TVs in the home network, takes an address typed by hand, and remembers the chosen TV.
- If the address of the TV changed, it is found again. Another device that got the old address is left alone.
- Six icons for the states instead of letters over the icon.
- English and Russian texts.

### Fixed
- The picture on the TV was lighter than in the browser with Video and Tab.

## [0.3.1] - 2027-01-01

### Added
- With Video and Tab, pause and play in the player on the page reach the TV at once.

### Fixed
- A pause is not lost at the start of a show or while the video is buffering, and a site cannot undo it by itself.

## [0.3.0] - 2027-01-01

### Added
- Video, the second way to show: frames come straight from the video on the page, without capturing the screen. It is tried after Stream and before Tab.

## [0.2.1] - 2027-01-01

### Changed
- Access to a site is asked for on an ordinary click on the icon. The reason why Stream did not fit is in the log.

### Fixed
- Tab no longer loses frames when they are put on the grid of 60 per second, has the right brightness and captures the video larger.

## [0.2.0] - 2027-01-01

### Added
- Stream: the TV gets the original video of the site without re-encoding. If that fails, the tab is shown.

## [0.1.0] - 2027-01-01

### Added
- The first try: a Chrome extension and a helper in Go show a tab with sound on a TV over DLNA.
