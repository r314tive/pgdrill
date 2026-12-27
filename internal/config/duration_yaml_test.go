package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestDurationYAMLRejectsContainers(t *testing.T) {
	for _, field := range []string{"maximum_rto", "maximum_rpo", "maximum_backup_age"} {
		for _, value := range []string{"{}", "[]", "{duration: 1h}", "[1h]", "!!null {}", "!!null []", "!<tag:yaml.org,2002:null> {}"} {
			t.Run(field+"/"+value, func(t *testing.T) {
				input := "provider:\n  type: wal-g\ntarget:\n  type: local\npolicy:\n  " + field + ": " + value + "\n"
				if _, err := Load(strings.NewReader(input), "yaml"); err == nil {
					t.Fatal("non-scalar policy duration silently disabled the limit")
				}
			})
		}
	}
}

func TestDurationYAMLPreservesScalarAliases(t *testing.T) {
	input := "provider:\n  type: wal-g\n  timeout: &deadline 30m\ntarget:\n  type: local\npolicy:\n  maximum_rto: *deadline\n"
	cfg, err := Load(strings.NewReader(input), "yaml")
	if err != nil || cfg.Provider.Timeout.Duration != 30*time.Minute || cfg.Policy.MaximumRTO.Duration != 30*time.Minute {
		t.Fatalf("valid duration alias: provider=%s policy=%s err=%v", cfg.Provider.Timeout.Duration, cfg.Policy.MaximumRTO.Duration, err)
	}
}

func TestDurationYAMLScalarRoundTrip(t *testing.T) {
	for _, duration := range []time.Duration{0, time.Millisecond, 90 * time.Second, 24 * time.Hour, -time.Second} {
		t.Run(duration.String(), func(t *testing.T) {
			input := struct {
				Timeout Duration `yaml:"timeout"`
			}{Timeout: Duration{Duration: duration}}
			payload, err := yaml.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			var node yaml.Node
			if err := yaml.Unmarshal(payload, &node); err != nil {
				t.Fatal(err)
			}
			if node.Content[0].Content[1].Kind != yaml.ScalarNode {
				t.Fatalf("duration encoded as a non-scalar: %s", payload)
			}
			var decoded struct {
				Timeout Duration `yaml:"timeout"`
			}
			if err := yaml.Unmarshal(payload, &decoded); err != nil || decoded.Timeout.Duration != duration {
				t.Fatalf("duration round trip: got=%s want=%s err=%v", decoded.Timeout.Duration, duration, err)
			}
		})
	}
}

func TestDurationYAMLNullAndEmptyRemainZero(t *testing.T) {
	for _, value := range []string{"null", "~", `""`, `"  "`} {
		var decoded struct {
			Timeout Duration `yaml:"timeout"`
		}
		if err := yaml.Unmarshal([]byte("timeout: "+value), &decoded); err != nil || decoded.Timeout.Duration != 0 {
			t.Fatalf("empty YAML duration %s: got=%s err=%v", value, decoded.Timeout.Duration, err)
		}
	}
	value := Duration{Duration: time.Hour}
	if err := value.UnmarshalYAML(nil); err != nil || value.Duration != 0 {
		t.Fatalf("nil YAML duration: got=%s err=%v", value.Duration, err)
	}
}
