package netenforce

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/crispuscrew/zinc/common/domain/network"
	"github.com/crispuscrew/zinc/common/domain/nftrules"
	"github.com/crispuscrew/zinc/common/domain/schema"
	"github.com/crispuscrew/zinc/container/runner/domain/options"
	"github.com/crispuscrew/zinc/container/runner/ports"
)

const (
	pastaDevice  = "eth0"
	pastaAddress = "192.0.2.2"
	pastaPrefix  = pastaAddress + "/24"
	pastaGateway = "192.0.2.1"
	pastaMAC     = "02:5a:49:4e:43:01"
	pastaLabel   = "io.zinc.network=pasta"
	pastaNetwork = "pasta:--ipv4-only,--address," + pastaPrefix + ",--gateway," + pastaGateway +
		",--ns-ifname," + pastaDevice + ",--no-map-gw,--no-icmp,-t,none,-u,none,-T,none,-U,none"
)

func renderPasta(cfg schema.AppConfig, mac string) (string, error) {
	meta := cfg.NetworkMeta
	if len(cfg.RunnerFlags) != 0 || len(meta.Interfaces) != 1 ||
		len(meta.DNS.ResolversByPriority) != 0 {
		return "", fmt.Errorf("filtered pasta requires one interface and no configured DNS or RunnerFlags; use provisioned networking for other policies")
	}
	for index, rule := range meta.RulesByPriority {
		if !pastaRule(rule) {
			return "", fmt.Errorf("pasta rule[%d]: require Self to Any, literal IPv4 /32 destinations, destination ports and explicit TCP/UDP; use provisioned networking for other policies", index)
		}
	}
	return nftrules.RenderResolved(network.Resolved{
		Config: cfg,
		Topology: network.Topology{Mode: network.Container, Interfaces: []network.Attachment{{
			InterfaceID: meta.Interfaces[0].ID, Device: pastaDevice, MAC: mac, Addresses: []string{pastaAddress},
		}}},
	})
}

func pastaRule(rule schema.NetworkRule) bool {
	target := rule.To.Filter
	if rule.From.Type != schema.NetworkPeerSelf || rule.To.Type != schema.NetworkPeerAny ||
		len(rule.Domains) != 0 || len(rule.From.Filter.IPv6CIDR) != 0 || len(target.IPv6CIDR) != 0 ||
		len(target.IPv4CIDR) == 0 || len(target.Ports) == 0 || len(rule.Protocols) == 0 {
		return false
	}
	for _, protocol := range rule.Protocols {
		if protocol != schema.NetworkTCP && protocol != schema.NetworkUDP {
			return false
		}
	}
	guest := netip.MustParsePrefix(pastaPrefix).Masked()
	for _, value := range target.IPv4CIDR {
		prefix, err := netip.ParsePrefix(value)
		if err != nil || prefix.Bits() != 32 || !prefix.Addr().Is4() ||
			!prefix.Addr().IsGlobalUnicast() || guest.Contains(prefix.Addr()) {
			return false
		}
	}
	return true
}

func (enforcer Enforcer) preparePasta(cfg schema.AppConfig, opt options.HostOptions) (ports.NetworkPlan, error) {
	mac := pastaMAC
	if len(cfg.NetworkMeta.Interfaces) == 1 && cfg.NetworkMeta.Interfaces[0].MacAddress != "" {
		mac = strings.ToLower(cfg.NetworkMeta.Interfaces[0].MacAddress)
	}
	rules, err := renderPasta(cfg, mac)
	if err != nil {
		return ports.NetworkPlan{}, err
	}
	check := enforcer.Rootless
	if check == nil {
		check = requireRootless
	}
	if err := check(); err != nil {
		return ports.NetworkPlan{}, err
	}
	pod := PodName(cfg.AppNameID)
	create := []string{"pod", "create", "--name", pod, "--label", pastaLabel,
		"--infra=true", "--share=ipc,net,uts", "--network", pastaNetwork + ",--ns-mac-addr," + mac,
		"--dns", "none", "--no-hosts"}
	if cfg.InternalUserMeta.KeepUserID {
		create = append(create, "--userns=keep-id")
	}
	script := `set -eu
addresses=$(ip -o -4 addr show dev ` + pastaDevice + `)
link=$(ip -o link show dev ` + pastaDevice + `)
test "$(printf '%s\n' "$addresses" | awk '{print $4}')" = ` + pastaPrefix + ` ||
    { echo 'unexpected pasta IPv4 address' >&2; exit 1; }
test "$(printf '%s\n' "$link" | awk '{for (field=1; field<NF; field++) if ($field=="link/ether") print $(field+1)}')" = ` + mac + ` ||
    { echo 'unexpected pasta MAC address' >&2; exit 1; }
exec nft -f -`
	return ports.NetworkPlan{
		Args: []string{"--pod", pod, "--env-host=false", "--http-proxy=false"},
		Steps: []ports.Command{
			{Args: create, Desc: "create private filtered pasta pod"},
			{Args: pastaHelper(pod, helperImage(opt), "sh", "-c", script), Stdin: rules, Desc: "verify pasta interface and lock nft before app"},
		},
	}, nil
}

func requireRootless() error {
	value, err := podmanOutput("info", "--format", "{{.Host.Security.Rootless}}")
	if err != nil {
		return err
	}
	if strings.TrimSpace(value) != "true" {
		return fmt.Errorf("filtered pasta requires rootless Podman")
	}
	return nil
}

func pastaHelper(pod, image string, command ...string) []string {
	return append([]string{"run", "--pod", pod, "--rm", "-i", "--pull", "never", "--user", "0",
		"--security-opt", "no-new-privileges", "--cap-drop", "all", "--cap-add", "NET_ADMIN",
		"--env-host=false", "--http-proxy=false", "--entrypoint", "[]", image}, command...)
}
