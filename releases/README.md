# Release assets

`v1.0.0-beta.1` publishes these ARM64 binaries:

| Asset | Target |
|---|---|
| `snowman-linux-arm64` | Linux ARM64 (`linux/arm64`) |
| `snowman-android-arm64` | Android/Termux ARM64 (`android/arm64`) |
| `SHA256SUMS` | SHA-256 checksums for both binaries |

Build from the project root:

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o releases/snowman-linux-arm64 ./cmd/snowman
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o releases/snowman-android-arm64 ./cmd/snowman
sha256sum releases/snowman-linux-arm64 releases/snowman-android-arm64 > releases/SHA256SUMS
```

Upload these assets to the GitHub release tagged `v1.0.0-beta.1`. The CI release workflow builds, checksums, and uploads these assets. Generated binaries and checksum files stay out of Git history.
