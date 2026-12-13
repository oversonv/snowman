# Executable architecture rules

The checks live in `architecture_rules_test.go`. They use the Go standard library and allow only the audit findings listed below until their fix batches remove each violation.

1. **Invocation ownership:** CLI cancellation and logging context belongs to one invocation; do not publish it through a package-global mutable slot. Current allow-list entry: `P3-02-1`.
2. **Causal errors:** dependency-resolution boundaries retain the typed cause instead of embedding only `err.Error()` in a new error. Current allow-list entry: `P3-03-1`.
3. **Rollback diagnostics:** when both mutation and rollback fail, keep the initiating cause inspectable along with rollback failure. Current allow-list entry: `P3-08-1`.
4. **Validated migration:** reject null legacy database input before replacing it with an empty database or writing the migrated file. Current allow-list entry: `P3-09-1`.
5. **Repository failure semantics:** report repository failure when no index loaded successfully; reserve dependency absence for successful index lookup. Current allow-list entry: `P3-14-1`.

The test detects these five known source patterns and requires the detected set to equal the allow-list. A new violation fails the suite. Each fix batch must remove its finding ID from the allow-list after the behavior is corrected.
