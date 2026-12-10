package profilestore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// seedVersionPrefix starts the id of every version a migration seeds; one that is still a profile's current version
// is a version no operator applied.
const seedVersionPrefix = "pfv_seed"

// SeedDefaults applies, at start, each *.yaml of files at most once per deployment, as ApplyProfile does (issue
// #2438). Missing is no profile of the name, or one still on a migration's seed version, which migrations 00102,
// 00111 and 00115 also treat as not the owner's. Each default name is recorded in seeded_default_profiles in the same
// transaction so a profile the operator deletes later (including an unused one removed completely by DeleteProfile)
// is not brought back, and an existing deployment's operator-applied version is left as it is. It returns the profile
// versions it applied; a file that fails is returned in the error after the others were tried. Learned from Keycloak's
// --import-realm, which skips what exists (docs/guides/server/importExport.adoc:154), and Gitea's layers, where the
// custom one wins over the embedded (modules/options/base.go:15-16).
func (s *Store) SeedDefaults(ctx context.Context, files fs.FS) ([]Profile, error) {
	names, err := fs.Glob(files, "*.yaml")
	if err != nil {
		return nil, fmt.Errorf("listing the default profiles: %w", err)
	}

	var (
		applied []Profile
		failed  []error
	)

	for _, file := range names {
		name := strings.TrimSuffix(file, ".yaml")

		source, err := fs.ReadFile(files, file)
		if err != nil {
			failed = append(failed, fmt.Errorf("reading %s: %w", file, err))

			continue
		}

		var (
			p   Profile
			did bool
		)

		if err := s.write(ctx, func(q *store.Queries, now int64) error {
			seeded, err := q.HasSeededDefaultProfile(ctx, name)
			if err != nil {
				return fmt.Errorf("checking default profile seed %s: %w", name, err)
			}

			if seeded {
				return nil
			}

			missing, err := missingProfile(ctx, q, name)
			if err != nil {
				return err
			}

			if missing {
				d, err := ParseProfile(name, string(source))
				if err != nil {
					return err
				}

				p, did, _, err = s.ApplyTx(ctx, q, now, d)
				if err != nil {
					return err
				}
			}

			if err := q.RecordSeededDefaultProfile(ctx, store.RecordSeededDefaultProfileParams{
				Name: name,
				Now:  now,
			}); err != nil {
				return fmt.Errorf("recording default profile seed %s: %w", name, err)
			}

			return nil
		}); err != nil {
			failed = append(failed, fmt.Errorf("default profile %s: %w", name, err))

			continue
		}

		if did {
			applied = append(applied, p)
		}
	}

	return applied, errors.Join(failed...)
}

// missingProfile reports whether a profile is to be made from its default: there is none, or its current version is
// a migration's seed and it is not deleted.
func missingProfile(ctx context.Context, q *store.Queries, name string) (bool, error) {
	row, err := q.GetProfileEvenDeleted(ctx, name)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("reading profile %s: %w", name, err)
	}

	return !row.DeletedAt.Valid && strings.HasPrefix(row.CurrentVersionID, seedVersionPrefix), nil
}
