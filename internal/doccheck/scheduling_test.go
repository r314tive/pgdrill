package doccheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSchedulingExamplesMatchBothOperatorGuides(t *testing.T) {
	root := repositoryRoot(t)
	manifest := loadPublicDocsManifest(t, filepath.Join(root, "docs", "public-docs-manifest.yaml"))
	for _, locale := range manifest.Locales {
		page := readPublicPage(t, root, locale, "operations/scheduling.md")
		for _, command := range []string{
			"sudo journalctl -u pgdrill-cluster-a.service --since today --output=verbose --no-pager",
			"sudo journalctl _SYSTEMD_INVOCATION_ID='<invocation-id>' --no-pager",
		} {
			if !strings.Contains(page, command) {
				t.Errorf("%s scheduling guide lacks completed-invocation inspection: %s", locale.Code, command)
			}
		}
	}
	for _, name := range []string{"pgdrill-cluster-a.service", "pgdrill-cluster-a.timer", "pgdrill-cluster-a.cron"} {
		body, err := os.ReadFile(filepath.Join(root, "examples", "scheduling", name))
		if err != nil {
			t.Fatal(err)
		}
		for _, locale := range manifest.Locales {
			page := readPublicPage(t, root, locale, "operations/scheduling.md")
			if strings.Count(page, string(body)) != 1 {
				t.Errorf("%s scheduling guide must contain the exact %s example once", locale.Code, name)
			}
		}
		if name == "pgdrill-cluster-a.service" {
			for _, directive := range []string{
				"Type=oneshot", "User=pgdrill", "Group=pgdrill", "UMask=0077",
				"WorkingDirectory=/var/lib/pgdrill", "EnvironmentFile=/etc/pgdrill/cluster-a.env",
				"ExecStart=/usr/local/bin/pgdrill run -f /etc/pgdrill/cluster-a.yaml -history-dir /var/lib/pgdrill/history",
				"TimeoutStartSec=12h", "TimeoutStopSec=30min", "KillMode=mixed", "KillSignal=SIGTERM", "Restart=no",
			} {
				if !strings.Contains(string(body), "\n"+directive+"\n") {
					t.Errorf("service no longer satisfies reviewed lifecycle: missing %s", directive)
				}
			}
			for _, forbidden := range []string{"SuccessExitStatus=", "RemainAfterExit=", "ExecStopPost=", "RuntimeMaxSec=", "-run-id", "-attempt-id"} {
				if strings.Contains(string(body), forbidden) {
					t.Errorf("service adds an unreviewed lifecycle setting: %s", forbidden)
				}
			}
		}
		if name == "pgdrill-cluster-a.cron" {
			if !strings.Contains(string(body), "0 2 * * 0 root /usr/bin/systemctl start pgdrill-cluster-a.service\n") || strings.Contains(string(body), "pgdrill run") {
				t.Fatal("cron must trigger the same service, not a second execution path")
			}
		}
	}
}
