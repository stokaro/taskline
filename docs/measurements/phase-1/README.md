# Phase 1 release inventory

Taskline 0.3.0 is a source release for macOS 26.0 or later on Apple Silicon. See the [verification report and recovery steps](../phase-1.md) and [source installation instructions](../../../CONTRIBUTING.md#installing-a-build-from-source). The app, Share extension and local helper ship together. Independent replacement of the helper is unsupported.

## Scope

- [Compatibility and provenance](support.json) identifies the release, supported pairing, migration checkpoints, lockfile hashes and CI evidence. The [build record](source-build.json) comes from the isolated installation on macOS.
- The [Go SBOM](helper.cdx.json) covers the standard library and modules selected for the bundled CLI and helper. Its module pseudo-version identifies the candidate commit before tagging. The desktop version comes from the app and Share bundle metadata.
- The [Swift SBOM](desktop.cdx.json) covers the package pinned in [Package.resolved](../../../apps/macos/Taskline.xcodeproj/project.xcworkspace/xcshareddata/swiftpm/Package.resolved). Apple system frameworks and SDKs are platform prerequisites. The inventories exclude test and build tools.
- The [license inventory](licenses.json) records the release components, their license identifiers and SHA-256 digests of the license and notice files checked on 2027-01-01. The [project license](../../../LICENSE) applies to Taskline itself. Dependency licenses and their notices still apply to the corresponding components.

## License review

The CycloneDX evidence fields are scanner observations. The license inventory uses the declarations in the pinned distributions. The following cases need context.

- The [MCP Go SDK v1.8.0 license](https://github.com/modelcontextprotocol/go-sdk/blob/v1.8.0/LICENSE) assigns CC BY 4.0 to documentation. The code includes Apache-2.0 contributions and contributions remaining under MIT. The inventory records both.
- The primary licenses of `modernc.org/libc`, `modernc.org/memory` and `modernc.org/sqlite` are BSD-3-Clause. The license files for embedded material include additional terms. Check `LICENSE-3RD-PARTY.md` in the pinned libc and SQLite modules, including the inherited musl, go-netdb and NixOS notices. The translated SQLite 3.54.1 engine is public domain. The helper does not import the optional sqlite-vec package. The inventory identifies the upstream notices even where they also cover material outside this build.
- The [Go standard library](https://github.com/golang/go/blob/go1.27.5/LICENSE) uses BSD-3-Clause. [KeyboardShortcuts 3.1.0](https://github.com/sindresorhus/KeyboardShortcuts/blob/772133d9dbe800fdac0473226822994c5c162c58/license) uses MIT.

## Reproduction

Use a clean checkout of the candidate listed in `support.json`, before applying any local release tag. The tools used were cyclonedx-gomod v1.12.0 and Syft v1.58.0. Run from the repository root with the pinned Go toolchain.

```sh
GOARCH=arm64 GOOS=darwin GOFLAGS=-trimpath CGO_ENABLED=1 \
  cyclonedx-gomod app -main cmd/taskline -json -std -licenses -noserial -notimestamp -output /tmp/taskline-helper.cdx.json
SYFT_CHECK_FOR_APP_UPDATE=false syft scan --source-name Taskline --source-version 0.3.0 \
  dir:apps/macos/Taskline.xcodeproj/project.xcworkspace/xcshareddata/swiftpm \
  -o cyclonedx-json=/tmp/taskline-desktop.cdx.json
```

Compare package identities, versions and hashes. Syft assigns a new serial number and timestamp to each generation. For the Go dependencies, decode the base64 portion of each `h1:` module checksum from the installed helper's build information and compare its bytes to the component's hexadecimal SHA-256 field. Check every linked module and compare the standard library separately to the Go toolchain version. For Swift, match the package identity and version to the pin and use its revision to locate the license.
