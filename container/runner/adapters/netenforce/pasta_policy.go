package netenforce

import (
	"fmt"
	"net/netip"
	"slices"
	"sort"

	provision "github.com/crispuscrew/zinc/common/adapters/network"
	"github.com/crispuscrew/zinc/common/domain/network"
	"github.com/crispuscrew/zinc/common/domain/schema"
)

type pastaPolicy struct {
	resolved network.Resolved
	hosts    []string
	ipv4     bool
	ipv6     bool
}

func preparePastaPolicy(cfg schema.AppConfig, mac string, lookup provision.Lookup) (pastaPolicy, error) {
	meta := cfg.NetworkMeta
	if len(cfg.RunnerFlags) != 0 || len(meta.Interfaces) != 1 {
		return pastaPolicy{}, fmt.Errorf("filtered pasta requires one interface and no RunnerFlags; use provisioned networking for other policies")
	}
	names := map[string][]netip.Addr{}
	for index, rule := range meta.RulesByPriority {
		if !pastaRule(rule) {
			return pastaPolicy{}, fmt.Errorf("pasta rule[%d]: require Self to Any, literal /32 or /128 destinations or Domains, destination ports, and explicit TCP/UDP", index)
		}
		for _, name := range rule.Domains {
			names[name] = nil
		}
	}
	const maxNames = 32
	if len(names) > maxNames {
		return pastaPolicy{}, fmt.Errorf("filtered pasta allows at most %d distinct domain names", maxNames)
	}
	if len(names) == 0 && len(meta.DNS.ResolversByPriority) != 0 {
		return pastaPolicy{}, fmt.Errorf("filtered pasta uses configured DNS for Domains only; guest DNS proxy requires provisioned networking")
	}
	result := pastaPolicy{resolved: network.Resolved{Config: cfg}}
	if len(names) > 0 {
		if lookup == nil {
			return pastaPolicy{}, fmt.Errorf("filtered pasta Domains require a configured resolver; no host fallback")
		}
		if err := provision.ResolveDomains(&result.resolved, pastaLookup(lookup, names)); err != nil {
			return pastaPolicy{}, err
		}
	}
	for index, rule := range meta.RulesByPriority {
		if len(rule.Domains) == 0 {
			result.ipv4 = result.ipv4 || len(rule.To.Filter.IPv4CIDR) > 0
			result.ipv6 = result.ipv6 || len(rule.To.Filter.IPv6CIDR) > 0
			continue
		}
		for _, value := range result.resolved.Domains[cfg.AppNameID][index] {
			address := netip.MustParseAddr(value)
			if address.Is4() && matchesPastaFamily(rule, true) {
				result.ipv4 = true
			}
			if address.Is6() && matchesPastaFamily(rule, false) {
				result.ipv6 = true
			}
		}
	}
	if !result.ipv6 {
		result.ipv4 = true
	}
	attachment := network.Attachment{InterfaceID: meta.Interfaces[0].ID, Device: pastaDevice, MAC: mac}
	if result.ipv4 {
		attachment.Addresses = append(attachment.Addresses, pastaAddress)
	}
	if result.ipv6 {
		attachment.Addresses = append(attachment.Addresses, pastaIPv6)
	}
	result.resolved.Topology = network.Topology{Mode: network.Container, Interfaces: []network.Attachment{attachment}}
	for name, addresses := range names {
		for _, address := range addresses {
			if address.Is4() && result.ipv4 || address.Is6() && result.ipv6 {
				result.hosts = append(result.hosts, name+":"+address.String())
			}
		}
	}
	sort.Strings(result.hosts)
	return result, nil
}

func pastaRule(rule schema.NetworkRule) bool {
	target := rule.To.Filter
	if rule.From.Type != schema.NetworkPeerSelf || rule.To.Type != schema.NetworkPeerAny ||
		len(target.IPv4CIDR)+len(target.IPv6CIDR)+len(rule.Domains) == 0 ||
		len(target.Ports) == 0 || len(rule.Protocols) == 0 {
		return false
	}
	for _, protocol := range rule.Protocols {
		if protocol != schema.NetworkTCP && protocol != schema.NetworkUDP {
			return false
		}
	}
	return pastaPrefixes(target.IPv4CIDR, 32) && pastaPrefixes(target.IPv6CIDR, 128)
}

func pastaPrefixes(values []string, bits int) bool {
	for _, value := range values {
		prefix, err := netip.ParsePrefix(value)
		if err != nil || prefix.Bits() != bits || prefix.Addr().BitLen() != bits || !pastaDestination(prefix.Addr()) {
			return false
		}
	}
	return true
}

func matchesPastaFamily(rule schema.NetworkRule, ipv4 bool) bool {
	for _, filter := range []schema.NetworkPeerFilter{rule.From.Filter, rule.To.Filter} {
		if len(filter.IPv4CIDR)+len(filter.IPv6CIDR) == 0 {
			continue
		}
		if ipv4 && len(filter.IPv4CIDR) == 0 || !ipv4 && len(filter.IPv6CIDR) == 0 {
			return false
		}
	}
	return true
}

func pastaLookup(lookup provision.Lookup, names map[string][]netip.Addr) provision.Lookup {
	return func(meta schema.DNSMeta, name string) ([]netip.Addr, error) {
		if addresses := names[name]; addresses != nil {
			return addresses, nil
		}
		addresses, err := lookup(meta, name)
		if err != nil {
			return nil, err
		}
		const maxAnswers = 16
		if len(addresses) > maxAnswers || slices.ContainsFunc(addresses, func(address netip.Addr) bool {
			return !pastaDestination(address)
		}) {
			return nil, fmt.Errorf("unsupported DNS answers for filtered pasta")
		}
		addresses = slices.Clone(addresses)
		slices.SortFunc(addresses, netip.Addr.Compare)
		names[name] = slices.Compact(addresses)
		return names[name], nil
	}
}
