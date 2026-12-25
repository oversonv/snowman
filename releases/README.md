# Release assets

The current release (v2.2.2 at this revision — re-point this label on each release) publishes these binaries:

| Asset | Target |
|---|---|
| `snowman-linux-amd64` | Linux x86_64 (`linux/amd64`) |
| `snowman-linux-arm64` | Linux ARM64 (`linux/arm64`) |
| `snowman-android-arm64` | Android/Termux ARM64 (`android/arm64`) |
| `SHA256SUMS` | SHA-256 checksums for all binaries |

Building requires Go 1.20 or newer (see `go.mod` and the README badge).

Build from the project root:

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o releases/snowman-linux-amd64 ./cmd/snowman
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o releases/snowman-linux-arm64 ./cmd/snowman
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o releases/snowman-android-arm64 ./cmd/snowman
sha256sum releases/snowman-linux-amd64 releases/snowman-linux-arm64 releases/snowman-android-arm64 > releases/SHA256SUMS
```

The CI release workflow builds and uploads these assets. Generated binaries and checksum files stay out of Git history.
