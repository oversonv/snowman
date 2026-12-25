# SPKG-only migration plan

Status: implemented in this source tree. External repository and package input is SPKG/2 only.

## Goal

Remove DEB/APT as a supported repository and package-ingestion path while keeping Snowman's Store, profiles, generations, dependency solver, launchers and transaction model. SPKG/2 is the only supported external package format.

## Implementation steps

1. **Remove Debian archive ingestion.** Delete `internal/archive/deb` and its parser, converter, decompressor, dependency parser and DEB-specific tests. The Store accepts SPKG/2 input (plus its private internal ZIP staging representation) and does not dispatch `.deb` archives.
2. **Make the repository client SPKG-only.** Move the signed `index.json` client into `internal/repository/spkg`. Keep signature verification, package SHA-256/size checks, index caching/snapshots, HTTP safety and version selection. Remove APT `Release`, `Packages`, `InRelease`, `Provides` and Debian package-download paths.
3. **Remove host package-manager integration.** Delete the `dpkg` platform adapter and host-`dpkg` dependency lookup. `doctor` checks the tools used by the SPKG path (`gpgv` and `zstd`), not DEB-only decompression tooling. *(Superseded in part: verification/decompression later moved fully in-process — ProtonMail go-crypto OpenPGP and klauspost/compress zstd — so `doctor` reports built-in backends and no external `gpgv`/`zstd` binaries are required.)*
4. **Make the CLI SPKG-only.** Remove the public `--format apt|spkg` and APT suite options from channel installation. Newly created channels contain only `name`, `url` and optional `keyring`; the default configuration contains only the built-in `spkg` channel.
5. **Remove APT configuration compatibility.** Channel records contain only `name`, `url` and optional `keyring`. TOML and JSON decoders reject `format`, `distribution`, `component` and other unknown channel selectors; old APT channel files must be replaced manually.
6. **Remove DEB test inputs and prefix fixups.** Integration fixtures use SPKG/2 tar archives, signed test indexes, package hashes and zstd conversion. The consumer preserves SPKG payload paths exactly; it does not strip Termux `data/data/.../files/usr` prefixes, fold `/usr/bin` into `bin`, or relocate `/usr/share` into another tree.
7. **Update documentation.** README, architecture docs and the configuration example describe SPKG/2 as the sole supported format, document the `gpgv`/`zstd` requirements and the exact channel schema. *(Superseded in part: step 3's follow-up made OpenPGP/zstd in-process, so current docs state that no external `gpgv` or `zstd` binaries are needed; the exact `name`/`url`/`keyring` channel schema is unchanged.)*
8. **Verify the result.** Build all Go packages, run package tests, architecture tests and SPKG CLI integration tests. Run the full CLI test package separately where its signed-repository integration runtime allows.

## Deliberately retained

- `internal/version/debian.go` implements Debian-style version-string ordering. SPKG metadata can contain upstream version strings in this syntax; this is not a DEB parser and does not invoke `dpkg` at runtime.
- Legacy APT channel fields/markers are not part of the configuration model. Both TOML and JSON channel decoders reject them as unsupported fields.
- SPKG payload entries are already relative to the target prefix. Snowman preserves those paths; it performs archive-safety normalization only, not package-prefix conversion.
- Existing installed Store artifacts, profiles and generations are not deleted as part of the format migration. They remain local Store state; new downloads and repairs require an SPKG/2 source.
- The Store's private ZIP is an internal staging representation. It is not an externally supported package format.

## Acceptance criteria

- No `internal/archive/deb`, `internal/repository/apt` or `internal/platform/dpkg.go` source remains.
- No production import or runtime path can parse `.deb`, load an APT index or invoke the host package manager.
- The public channel-install command has no APT format/suite options.
- Fresh configuration seeds only the signed `spkg` channel.
- A downloaded package must have SPKG zstd magic, match the signed index SHA-256/size and pass Store manifest/checksum validation.
- README and architecture docs state SPKG/2-only behavior and describe the strict `name`/`url`/`keyring` channel schema.
- No Termux `termux-exec` preload/re-exec compatibility path remains; SPKG scripts and binaries must be built for the target platform/prefix.
