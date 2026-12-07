package netenforce

import (
	"net/netip"
	"strings"
)

const (
	pastaIPv6      = "2001:db8::2"
	pastaPrefix6   = pastaIPv6 + "/64"
	pastaGateway6  = "fe80::1"
	pastaRouterMAC = "02:5a:49:4e:43:02"
)

var pastaLocal = [...]netip.Prefix{netip.MustParsePrefix(pastaPrefix).Masked(), netip.MustParsePrefix(pastaPrefix6).Masked()}

func pastaDestination(address netip.Addr) bool {
	return address.IsGlobalUnicast() && !address.Is4In6() && address.Zone() == "" &&
		!pastaLocal[0].Contains(address) && !pastaLocal[1].Contains(address)
}

func pastaNetwork(policy pastaPolicy, mac string) string {
	flags := []string{"--ns-ifname", pastaDevice, "--ns-mac-addr", mac, "--no-map-gw", "--no-icmp",
		"-t", "none", "-u", "none", "-T", "none", "-U", "none"}
	if !policy.ipv6 {
		flags = append(flags, "--ipv4-only")
	} else if !policy.ipv4 {
		flags = append(flags, "--ipv6-only")
	}
	if policy.ipv4 {
		flags = append(flags, "--address", pastaPrefix, "--gateway", pastaGateway)
	}
	if policy.ipv6 {
		flags = append(flags, "--address", pastaPrefix6, "--gateway", pastaGateway6, "--mac-addr", pastaRouterMAC)
	}
	return "pasta:" + strings.Join(flags, ",")
}

func pastaSetup(policy pastaPolicy, mac string) string {
	script := `set -eu
link=$(ip -o link show dev ` + pastaDevice + `)
test "$(printf '%s\n' "$link" | awk '{for (field=1; field<NF; field++) if ($field=="link/ether") print $(field+1)}')" = ` + mac + ` ||
    { echo 'unexpected pasta MAC address' >&2; exit 1; }
`
	if policy.ipv4 {
		script += pastaCheckAddress("-4", pastaPrefix)
	}
	if policy.ipv6 {
		script += pastaCheckAddress("-6", pastaPrefix6)
		// The default-deny rules need no IPv6 neighbor-discovery exception.
		script += "ip -6 neigh replace " + pastaGateway6 + " lladdr " + pastaRouterMAC + " nud permanent dev " + pastaDevice + "\n"
	}
	return script + "exec nft -f -"
}

func pastaCheckAddress(family, prefix string) string {
	return "addresses=$(ip -o " + family + " addr show dev " + pastaDevice + " scope global)\n" +
		`test "$(printf '%s\n' "$addresses" | awk '{print $4}')" = ` + prefix + ` ||
    { echo 'unexpected pasta IP address' >&2; exit 1; }
`
}
