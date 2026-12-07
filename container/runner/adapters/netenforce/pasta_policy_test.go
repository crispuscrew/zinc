package netenforce

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/crispuscrew/zinc/common/domain/schema"
	"github.com/crispuscrew/zinc/container/runner/domain/options"
)

const pastaDomain = "test.example"
const externalIPv6 = "2001:db8:123::3"

func pastaDomainConfig() schema.AppConfig {
	cfg := pastaFixture()
	rule := &cfg.NetworkMeta.RulesByPriority[0]
	rule.Domains = []string{pastaDomain}
	rule.To.Filter.IPv4CIDR = nil
	cfg.NetworkMeta.DNS.ResolversByPriority = []schema.DNSResolver{{
		Protocol: schema.DNSTLS, Endpoint: "resolver.example", BootstrapIPs: []string{"198.51.100.18"},
	}}
	return cfg
}

func TestPastaPlansIPv6OnlyAndDualStack(t *testing.T) {
	noManifest(t)
	enforcer := Enforcer{Rootless: func() error { return nil }}
	for _, withIPv4 := range []bool{false, true} {
		cfg := pastaFixture()
		rule := &cfg.NetworkMeta.RulesByPriority[0]
		rule.To.Filter.IPv6CIDR = []string{externalIPv6 + "/128"}
		if !withIPv4 {
			rule.To.Filter.IPv4CIDR = nil
		}
		plan, err := enforcer.Prepare(cfg, options.HostOptions{})
		if err != nil {
			t.Fatal(err)
		}
		flags := flagValue(plan.Steps[0].Args, "--network")
		helper := strings.Join(plan.Steps[1].Args, " ")
		rules := plan.Steps[1].Stdin
		if strings.Contains(flags, "--ipv6-only") == withIPv4 || strings.Contains(flags, pastaPrefix) != withIPv4 ||
			strings.Contains(flags, "--ipv4-only") || !strings.Contains(flags, pastaPrefix6) ||
			!strings.Contains(helper, "ip -6 neigh replace "+pastaGateway6+" lladdr "+pastaRouterMAC) ||
			!strings.Contains(rules, externalIPv6) || !strings.Contains(rules, pastaIPv6) {
			t.Fatalf("incorrect IPv6 plan: %s\n%s\n%s", flags, helper, rules)
		}
	}
}

func TestPastaDomainSnapshotsMatchTheFirewallAndHosts(t *testing.T) {
	noManifest(t)
	cfg := pastaDomainConfig()
	cfg.NetworkMeta.RulesByPriority = append(cfg.NetworkMeta.RulesByPriority, cfg.NetworkMeta.RulesByPriority[0])
	calls := 0
	enforcer := Enforcer{
		Rootless: func() error { return nil },
		Lookup: func(meta schema.DNSMeta, name string) ([]netip.Addr, error) {
			calls++
			if name != pastaDomain || !slices.Equal(meta.ResolversByPriority[0].BootstrapIPs, []string{"198.51.100.18"}) ||
				meta.ResolversByPriority[0].Protocol != schema.DNSTLS {
				t.Fatalf("unexpected lookup: %s %+v", name, meta)
			}
			return []netip.Addr{netip.MustParseAddr(externalIPv6), netip.MustParseAddr("198.51.100.2"), netip.MustParseAddr(externalIPv6)}, nil
		},
	}
	plan, err := enforcer.Prepare(cfg, options.HostOptions{})
	if err != nil || calls != 1 {
		t.Fatalf("plan = %v, calls = %d, error = %v", plan, calls, err)
	}
	create := strings.Join(plan.Steps[0].Args, " ")
	rules := plan.Steps[1].Stdin
	if strings.Count(create, "--add-host ") != 2 || !strings.Contains(create, "--dns none --hosts-file=none") ||
		!strings.Contains(create, pastaDomain+":198.51.100.2") || !strings.Contains(create, pastaDomain+":"+externalIPv6) ||
		strings.Contains(create, "--ipv4-only") || strings.Contains(create, "--ipv6-only") {
		t.Fatal(create)
	}
	for _, value := range []string{"ip daddr { 198.51.100.2/32 }", "ip6 daddr { " + externalIPv6 + "/128 }", "dport { 443 }", "rule[1]"} {
		if !strings.Contains(rules, value) {
			t.Errorf("missing %q in rules: %s", value, rules)
		}
	}
	if strings.Contains(rules, "198.51.100.18") || strings.Contains(rules, "dport { 53 }") {
		t.Fatal("upstream DNS granted to the app")
	}
}

func TestPastaDomainLookupFailureLeavesNoPlan(t *testing.T) {
	noManifest(t)
	for _, testCase := range []struct {
		name    string
		address string
		failure error
	}{
		{"timeout", "", errors.New("lookup timeout")},
		{"empty", "", nil},
		{"link local", "fe80::1", nil},
		{"mapped IPv4", "::ffff:198.51.100.2", nil},
		{"pasta subnet", pastaIPv6, nil},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			enforcer := Enforcer{
				Rootless: func() error {
					t.Fatal("failed lookup reached Podman")
					return nil
				},
				Lookup: func(schema.DNSMeta, string) ([]netip.Addr, error) {
					if testCase.address != "" {
						return []netip.Addr{netip.MustParseAddr(testCase.address)}, nil
					}
					return nil, testCase.failure
				},
			}
			plan, err := enforcer.Prepare(pastaDomainConfig(), options.HostOptions{})
			if err == nil || len(plan.Steps) != 0 || len(plan.Args) != 0 {
				t.Fatalf("plan = %v, error = %v", plan, err)
			}
		})
	}
}
