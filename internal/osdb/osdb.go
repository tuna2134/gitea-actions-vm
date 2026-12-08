// Package osdb locates and loads the libosinfo database that osinfo-go
// resolves OS profiles from.
package osdb

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tuna2134/osinfo-go/osinfo"
)

// Common installed locations of the osinfo database, in order of preference.
var standardPaths = []string{
	"/usr/share/osinfo",
	"/usr/local/share/osinfo",
}

// Load finds the osinfo database and loads it.  An explicit path (from
// GAV_OSINFO_DB) always wins; otherwise the standard install locations and an
// osinfo-db git checkout next to the working directory are tried.
//
// It returns the loaded database and the path that was used.
func Load(explicit string) (*osinfo.DB, string, error) {
	candidates := []string{}
	if strings.TrimSpace(explicit) != "" {
		candidates = append(candidates, strings.TrimSpace(explicit))
	}
	candidates = append(candidates, standardPaths...)
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".local", "share", "osinfo"))
	}
	candidates = append(candidates, "./osinfo-db", "./third_party/osinfo-db")

	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if _, err := os.Stat(candidate); err != nil {
			continue
		}
		db, err := osinfo.Load(candidate)
		if err != nil {
			continue
		}
		return db, candidate, nil
	}

	return nil, "", fmt.Errorf(`osinfo database not found: install it (Debian/Ubuntu: apt install osinfo-db, Fedora: dnf install osinfo-db), set GAV_OSINFO_DB to a checkout of https://gitlab.com/libosinfo/osinfo-db, or create ./osinfo-db`)
}
