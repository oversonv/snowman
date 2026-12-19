package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/repository/apt"
	gversion "github.com/oversonv/snowman/internal/version"
)

// channelSnapshotForPlan builds the PROFILE-P2 lock snapshot: one
// entry per channel actually consulted for a resolved package in
// this plan, deterministic by (name, URL). A channel counts as
// consulted when its index is in plan.Indexes AND at least one
// resolved package was sourced from it (InstalledPackage.Source is
// the channel name at resolution) or is present in that index at
// the resolved version (fallback for packages reused from the
// store whose Source predates channel attribution). Indexes that
// were merely probed (loaded but contributed no resolved package)
// are excluded, as are channels never loaded.
//
// IndexIdentity comes from RepositoryIndex.IndexIdentity populated
// by the loaders (apt: hash of decompressed Packages bytes; spkg:
// hash of raw index.json). Synthetic/legacy loaders that leave it
// empty fall back to a deterministic SHA-256 of the marshaled
// Packages map, so the snapshot still records a stable identity.
func channelSnapshotForPlan(plan *PackagePlan, settings domain.Settings) []domain.ChannelSnapshot {
	if plan == nil || len(plan.Indexes) == 0 || len(plan.Resolved) == 0 {
		return nil
	}
	sourced := map[string]bool{}
	for _, pkg := range plan.Resolved {
		if pkg.Source != "" {
			sourced[pkg.Source] = true
		}
	}
	var snapshot []domain.ChannelSnapshot
	for _, ch := range settings.Channels {
		index, ok := plan.Indexes[apt.RepositoryIndexCacheKey(ch)]
		if !ok {
			continue
		}
		consulted := sourced[ch.Name]
		if !consulted {
			for _, pkg := range plan.Resolved {
				versions := index.Packages[gversion.NormalizePackageName(pkg.Name)]
				if _, _, found := apt.LookupRepositoryVersion(versions, pkg.Version); found {
					consulted = true
					break
				}
			}
		}
		if !consulted {
			continue
		}
		identity := index.IndexIdentity
		if identity == "" {
			if raw, err := json.Marshal(index.Packages); err == nil {
				sum := sha256.Sum256(raw)
				identity = hex.EncodeToString(sum[:])
			}
		}
		format := "apt"
		if apt.IsSnowpkgChannel(ch) {
			format = "spkg"
		}
		snapshot = append(snapshot, domain.ChannelSnapshot{
			Name:          ch.Name,
			URL:           ch.URL,
			Format:        format,
			IndexIdentity: identity,
		})
	}
	sort.Slice(snapshot, func(i, j int) bool {
		if snapshot[i].Name != snapshot[j].Name {
			return snapshot[i].Name < snapshot[j].Name
		}
		return snapshot[i].URL < snapshot[j].URL
	})
	return snapshot
}
