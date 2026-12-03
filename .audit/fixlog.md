audit(-1): restore test baseline — corrected TestEnvUpdateAliasIsRegistered to use the parsed options fields; go test ./... and go vet ./... pass, gofmt is clean.
audit(0): characterize audited failure behavior — null database migration, repository failures, flattened dependency causes, failed rollback causes, and shared CLI context; go test ./... and go vet ./... pass.
audit(1): install architecture ratchet — added source checks for the five verified architecture findings and a stale/new violation allow-list gate; go test ./..., go vet ./..., and gofmt pass.
audit(2): reject null legacy database — reject top-level null before migration writes; regression test verifies invalid_database and byte-preserving rejection; go test ./..., go vet ./..., and gofmt pass.
audit(3): preserve repository selection failures — return the last index-loading error when every repository fails and retain dependency_not_found for valid indexes with no match; go test ./..., go vet ./..., and gofmt pass.
audit(4): retain transaction failure causes — multi-wrap the initiating mutation failure and rollback error; regression test checks both error identities; go test ./..., go vet ./..., and gofmt pass.
