// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// The version lives in three places that have to agree: the daemon reports `version`, and the
// two package recipes carry it into the package names, the indexes and the tags
// (`v<version>` of the public repositories). release-repo.sh reads the daemon's constant and
// picks the packages by it, so a recipe left behind would ship packages the repository does not
// index. Checked here, since nothing else compares them.

import (
	"os"
	"regexp"
	"testing"
)

func TestPackageVersionsMatchTheClient(t *testing.T) {
	pattern := regexp.MustCompile(`(?m)^PKG_VERSION:=(\S+)$`)
	for _, makefile := range []string{"tailcoop/Makefile", "luci-app-tailcoop/Makefile"} {
		b, err := os.ReadFile(makefile)
		if err != nil {
			t.Fatal(err)
		}
		got := pattern.FindStringSubmatch(string(b))
		if got == nil {
			t.Fatalf("%s: no PKG_VERSION line", makefile)
		}
		if got[1] != version {
			t.Errorf("%s: PKG_VERSION %s, the client is %s", makefile, got[1], version)
		}
	}
	if version == "" || regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`).FindString(version) != version {
		t.Errorf("version %q is not X.Y.Z: the tag v<version> and the package names are derived from it", version)
	}
}
