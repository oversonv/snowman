# SPKG-only audit

## Result

The runtime and repository configuration are SPKG/2-only. The audit removed the remaining APT selector model, APT channel autodetection, the dead channel-format/suite arguments in CLI dispatch, and the old Termux `termux-exec` launcher/shellenv compatibility path.

## Removed

- `Channel` no longer carries `format`, `distribution`, `component`, or a repository architecture selector.
- Channel TOML and JSON decoders reject unknown channel keys, including the old APT selectors, instead of silently dropping them and treating the URL as SPKG.
- There is no APT URL classifier, Release/Packages client, `.deb` parser, Debian archive converter, or `dpkg` host integration.
- No consumer-side path rewrite strips `data/data/<app>/files/usr`, folds `/usr/bin` into `bin`, or moves `/usr/share` under a synthetic `usr` directory.
- Android launchers and `shellenv` no longer preload `termux-exec` to compensate for foreign Debian shebangs.
- Shell completion/man-page discovery now follows SPKG's prefix-relative `payload/share/...` paths.

## SPKG payload path contract

SPKG/2 payload names are relative to the target build/install prefix. Snowman copies those paths into the immutable Store artifact without semantic path conversion. A package built for Termux should contain the Termux layout under `payload/` (for example `payload/bin`, `payload/lib`, `payload/share`, `payload/etc`); a Linux package should contain the corresponding Linux layout. Snowman does not attempt to convert a package built for one prefix into another.

The SPKG archive consumer still performs archive-safety normalization (rejecting absolute paths, traversal and unsafe symlinks). That is input validation, not prefix relocation.

## Retained platform/runtime paths (not package-prefix fixups)

- `$PREFIX/bin` is still used for Snowman's own command links on Termux.
- `$PREFIX/share/snowman/snowpkg.gpg` is still a default location for Snowman's repository verification key.
- `$PREFIX/etc/resolv.conf` is still consulted as a Termux host resolver configuration fallback.
- `LD_LIBRARY_PATH` still includes the exact immutable Store directories containing packaged shared libraries; this is dynamic-library discovery for the Store layout, not a rewrite of package paths.
- `internal/version/debian.go` remains because SPKG metadata may use Debian-style version strings. It contains version parsing/ordering only and never invokes a system package manager.
- `maintainer/<name>` entries remain part of SPKG/2 metadata and are stored for inspection only; they are never executed. The allowed script names are validated as part of SPKG/2's own manifest schema.

## Persisted-generation compatibility

`ChannelSnapshot.Format` remains in the sealed generation wire model solely because it participates in the digest of already-written generation manifests. New snapshots always write `spkg`; no repository loader or install path dispatches on this field. Removing it without a generation-schema migration would invalidate existing sealed generations.

## Configuration impact

Channel entries now have exactly this shape:

```toml
[[channels]]
name = "spkg"
url = "https://oversonv.github.io/snowpkg"
keyring = "/path/to/snowpkg.gpg" # optional
```

Old channel entries containing APT selectors are rejected. Replace those entries manually with an SPKG/2 repository.
