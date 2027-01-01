# Contributing

Thanks for helping! Bug reports, ideas and pull requests are welcome, above all reports about other TVs: so far Mirrormere was tried on one, a Samsung UE40MU6100.

## Setup

Requires a Mac with Apple Silicon, Chrome 140+, Go (the version is in `helper/go.mod`) and Node 22+. ffmpeg 7+ is needed for the Stream way and for a part of the tests.

```sh
./install.sh            # builds the helper and registers it in Chrome
```

Then load the `ext` folder at `chrome://extensions`. After changes in `helper/` run `./install.sh` again, after changes in `ext/` reload the extension.

```sh
(cd helper && go vet ./... && go test ./...)
node --test test/*.test.mjs
swift tools/icons.swift # only if you change the icons
tools/package.sh        # dist/Mirrormere-<version>.zip
```

On an Intel build of Go add `GOARCH=arm64`. Tests that need ffmpeg take it from `FFMPEG=/path/to/ffmpeg` or from `PATH` and are skipped without it. They use a fake TV, no real one is touched.

## Guidelines

- How the parts work together is in [docs/architecture.md](docs/architecture.md).
- Texts for the user live in `ext/_locales`, in English and Russian. The helper sends a code of the reason, and the extension translates it. A test checks that every code has a text in both languages.
- Anything that comes from the network, a page or a playlist is not trusted: no `innerHTML`, no addresses outside the checks in `helper/discover.go` and `helper/proxy.go`.
- Never log full addresses of videos, they can contain tokens. In tests and examples use `192.168.1.50` and `02:00:00:00:00:01`.
- No new dependencies without a strong reason.
- Follow [Conventional Commits](https://www.conventionalcommits.org/) and update `CHANGELOG.md` under *Unreleased*.

By contributing you agree that your contributions are licensed under the MIT License.
