package release

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepositoryLicensingBoundary(t *testing.T) {
	root := filepath.Clean(filepath.Join("..", ".."))
	assertFileSHA256(
		t,
		filepath.Join(root, "LICENSES", "pgdrill-Internal-Use-1.0.txt"),
		"8934e089de12117a01800ccb28dc59781545112afca9267f2e07ccd45c57d67d",
	)
	assertFileSHA256(
		t,
		filepath.Join(root, "LICENSES", "PolyForm-Noncommercial-1.0.0.txt"),
		"c0ea4a896d2c8c394b29f9427589996db826cd501c512279ff0ed3ef48fabbe5",
	)
	assertFileSHA256(
		t,
		filepath.Join(root, "LICENSES", "Apache-2.0.txt"),
		"cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30",
	)

	// Keep the grant byte-identical to the canonical Apache text. Only
	// the application notice in the appendix carries project details.
	const maintainer = "Ilmar Yunusov <tanswis42@gmail.com>"
	canonical, err := os.ReadFile(filepath.Join(root, "LICENSES", "Apache-2.0.txt"))
	if err != nil {
		t.Fatal(err)
	}
	license, err := os.ReadFile(filepath.Join(root, "LICENSE"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(string(canonical), "[yyyy] [name of copyright owner]", "2026 "+maintainer, 1)
	if string(license) != want {
		t.Fatal("LICENSE must contain Apache-2.0 with the pgdrill copyright notice")
	}

	notice, err := os.ReadFile(filepath.Join(root, "NOTICE"))
	if err != nil {
		t.Fatalf("read NOTICE: %v", err)
	}
	if !strings.Contains(string(notice), "Maintainer: "+maintainer) ||
		!strings.Contains(string(notice), "Licensed under the Apache License, Version 2.0") {
		t.Fatal("NOTICE must identify the maintainer and the current license")
	}
	requiredNotice := "Required Notice: Copyright 2026 Ilmar Yunusov. Commercial licensing: tanswis42@gmail.com"
	if strings.Count(string(notice), requiredNotice) != 1 {
		t.Fatalf("NOTICE must contain the exact required notice once:\n%s", notice)
	}

	licensing, err := os.ReadFile(filepath.Join(root, "LICENSING.md"))
	if err != nil {
		t.Fatalf("read LICENSING.md: %v", err)
	}
	for _, required := range []string{
		"pgdrill Internal Use License 1.0",
		"LICENSES/pgdrill-Internal-Use-1.0.txt",
		"[Apache License, Version 2.0](LICENSE)",
		"LICENSES/PolyForm-Noncommercial-1.0.0.txt",
		"v0.3.0-alpha.32",
		"PolyForm-Noncommercial-1.0.0",
		"1f394e034609f3da0d7d547f96ed89b803e2ad07",
		"LICENSES/Apache-2.0.txt",
		"THIRD_PARTY_NOTICES.md",
		"tanswis42@gmail.com",
	} {
		if !strings.Contains(string(licensing), required) {
			t.Errorf("LICENSING.md does not contain %q", required)
		}
	}

	thirdPartyNotices, err := os.ReadFile(filepath.Join(root, "THIRD_PARTY_NOTICES.md"))
	if err != nil {
		t.Fatalf("read THIRD_PARTY_NOTICES.md: %v", err)
	}
	for _, required := range []string{
		"Copyright 2009 The Go Authors.",
		"Additional IP Rights Grant (Patents)",
		"github.com/ncruces/go-sqlite3 v0.35.3",
		"github.com/ncruces/go-sqlite3-wasm/v3 v3.2.35304",
		"github.com/ncruces/julianday v1.0.0",
		"Copyright (c) 2023 Nuno Cruces",
		"Copyright (c) 2026 Nuno Cruces",
		"Copyright (c) 2016 Marco Bambini",
		"Copyright (c) 2006-2010 Kirill Simonov",
		"Copyright (c) 2011-2019 Canonical Ltd",
		"LICENSES/Apache-2.0.txt",
	} {
		if !strings.Contains(string(thirdPartyNotices), required) {
			t.Errorf("THIRD_PARTY_NOTICES.md does not contain %q", required)
		}
	}

	goVersion, err := os.ReadFile(filepath.Join(root, ".go-version"))
	if err != nil {
		t.Fatalf("read .go-version: %v", err)
	}
	pinnedGoVersion := strings.TrimSpace(string(goVersion))
	if pinnedGoVersion == "" || !strings.Contains(
		string(thirdPartyNotices),
		"Go "+pinnedGoVersion,
	) {
		t.Fatalf("pinned release Go version %q is absent from THIRD_PARTY_NOTICES.md", pinnedGoVersion)
	}
	for _, module := range releaseRuntimeModules {
		required := module.Path + " " + module.Version
		if !strings.Contains(string(thirdPartyNotices), required) {
			t.Fatalf("runtime dependency %q is absent from THIRD_PARTY_NOTICES.md", required)
		}
	}
}

func assertFileSHA256(t *testing.T, path, want string) {
	t.Helper()
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(payload)
	if got := hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("SHA-256(%s) = %s, want %s", path, got, want)
	}
}
