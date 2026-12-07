package netenforce

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crispuscrew/zinc/common/domain/schema"
	"github.com/crispuscrew/zinc/container/runner/domain/options"
)

func pastaFixture() schema.AppConfig {
	cfg, _ := configured()
	cfg.InternalUserMeta.KeepUserID = true
	cfg.NetworkMeta.RulesByPriority[0].To.Filter = schema.NetworkPeerFilter{
		IPv4CIDR: []string{"198.51.100.2/32"}, Ports: []int{443},
	}
	cfg.NetworkMeta.RulesByPriority[0].Protocols = []schema.NetworkProtocol{schema.NetworkTCP, schema.NetworkUDP}
	return cfg
}

func noManifest(t *testing.T) string {
	runtime := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", runtime)
	t.Setenv("ZINC_NETWORK_MANIFEST_DIR", "")
	return runtime
}

func TestPastaPreparesRootlessPodBeforeFirewall(t *testing.T) {
	noManifest(t)
	enforcer := Enforcer{Rootless: func() error { return nil }}
	cfg := pastaFixture()
	plan, err := enforcer.Prepare(cfg, options.HostOptions{NetfilterImage: "localhost/custom:local"})
	steps := plan.Steps
	if err != nil || len(steps) != 2 {
		t.Fatalf("steps = %v, error = %v", steps, err)
	}
	create, helper := strings.Join(steps[0].Args, " "), strings.Join(steps[1].Args, " ")
	if !strings.HasPrefix(create, "pod create --name client-pod ") ||
		!strings.Contains(create, "--network pasta:") || !strings.Contains(create, "--dns none --no-hosts --userns=keep-id") ||
		!strings.Contains(create, "--ipv4-only") || strings.Contains(helper, "ip -6 neigh") ||
		!strings.Contains(create, "-t,none,-u,none,-T,none,-U,none") {
		t.Fatal(create)
	}
	if !strings.HasPrefix(helper, "run --pod client-pod ") || !strings.Contains(helper, "--cap-drop all --cap-add NET_ADMIN") ||
		!strings.Contains(helper, "--user 0 --security-opt no-new-privileges") ||
		!strings.Contains(helper, "localhost/custom:local sh") {
		t.Fatal(helper)
	}
	for _, value := range []string{"policy drop;", "198.51.100.2", "tcp dport", "udp dport", pastaAddress} {
		if !strings.Contains(steps[1].Stdin, value) {
			t.Errorf("rules missing %s", value)
		}
	}
	if !slices.Equal(plan.Args, []string{"--pod", "client-pod", "--env-host=false", "--http-proxy=false"}) {
		t.Fatal("app does not join the locked pod")
	}
}

func TestPastaWithNoRulesDeniesAll(t *testing.T) {
	noManifest(t)
	cfg := pastaFixture()
	cfg.NetworkMeta.RulesByPriority = nil
	plan, err := (Enforcer{Rootless: func() error { return nil }}).Prepare(cfg, options.HostOptions{})
	if err != nil || len(plan.Steps) != 2 {
		t.Fatalf("plan = %v, error = %v", plan, err)
	}
	if strings.Contains(plan.Steps[1].Stdin, "rule[0]") || strings.Count(plan.Steps[1].Stdin, "policy drop;") != 3 {
		t.Fatal("an empty policy was not rendered as default-deny")
	}
}

func TestPastaRefusesUnsupportedIntentBeforePodman(t *testing.T) {
	noManifest(t)
	cases := map[string]func(*schema.AppConfig){
		"raw override": func(cfg *schema.AppConfig) { cfg.RunnerFlags = append(cfg.RunnerFlags, "--network=host") },
		"two NICs": func(cfg *schema.AppConfig) {
			cfg.NetworkMeta.Interfaces = append(cfg.NetworkMeta.Interfaces, schema.NetworkInterface{ID: "other"})
		},
		"DNS": func(cfg *schema.AppConfig) {
			cfg.NetworkMeta.DNS.ResolversByPriority = []schema.DNSResolver{{Protocol: schema.DNSUDP, Endpoint: "9.9.9.9"}}
		},
		"domain": func(cfg *schema.AppConfig) { cfg.NetworkMeta.RulesByPriority[0].Domains = []string{"example.org"} },
		"host":   func(cfg *schema.AppConfig) { cfg.NetworkMeta.RulesByPriority[0].To.Type = schema.NetworkPeerHost },
		"internet": func(cfg *schema.AppConfig) {
			cfg.NetworkMeta.RulesByPriority[0].To.Type = schema.NetworkPeerInternet
		},
		"inbound": func(cfg *schema.AppConfig) {
			rule := &cfg.NetworkMeta.RulesByPriority[0]
			rule.From, rule.To = rule.To, rule.From
		},
		"no protocols": func(cfg *schema.AppConfig) { cfg.NetworkMeta.RulesByPriority[0].Protocols = nil },
		"no ports":     func(cfg *schema.AppConfig) { cfg.NetworkMeta.RulesByPriority[0].To.Filter.Ports = nil },
		"sctp": func(cfg *schema.AppConfig) {
			cfg.NetworkMeta.RulesByPriority[0].Protocols = []schema.NetworkProtocol{schema.NetworkSCTP}
		},
	}
	for _, address := range []string{"", "11.0.0.0/24", "169.254.1.2/32", "::ffff:11.0.0.2/32", "192.0.2.1/32"} {
		cases["address "+address] = func(cfg *schema.AppConfig) {
			cfg.NetworkMeta.RulesByPriority[0].To.Filter.IPv4CIDR = []string{address}
		}
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := pastaFixture()
			change(&cfg)
			enforcer := Enforcer{Rootless: func() error {
				t.Fatal("invalid policy reached Podman")
				return nil
			}}
			if plan, err := enforcer.Prepare(cfg, options.HostOptions{}); err == nil || len(plan.Steps) != 0 || len(plan.Args) != 0 {
				t.Fatalf("plan = %v, error = %v", plan, err)
			}
		})
	}
}

func TestPastaRefusesRootfulEngineBeforePodCreation(t *testing.T) {
	noManifest(t)
	rootful := errors.New("rootful Podman")
	enforcer := Enforcer{Rootless: func() error { return rootful }}
	if plan, err := enforcer.Prepare(pastaFixture(), options.HostOptions{}); !errors.Is(err, rootful) || len(plan.Steps) != 0 {
		t.Fatalf("plan = %v, error = %v", plan, err)
	}
}

func TestPastaNeverReplacesBrokenProvisioning(t *testing.T) {
	runtime := noManifest(t)
	cfg := pastaFixture()
	enforcer := Enforcer{Rootless: func() error {
		t.Fatal("fell back to pasta")
		return nil
	}}
	directory := filepath.Join(runtime, "zinc", "network")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(directory, cfg.AppNameID+".json")
	if err := os.WriteFile(manifest, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := enforcer.Prepare(cfg, options.HostOptions{}); err == nil || !strings.Contains(err.Error(), "manifest") {
		t.Fatalf("invalid manifest: %v", err)
	}
	t.Setenv("ZINC_NETWORK_MANIFEST_DIR", filepath.Join(runtime, "missing"))
	if _, err := enforcer.Prepare(cfg, options.HostOptions{}); err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("explicit missing manifest: %v", err)
	}
}
