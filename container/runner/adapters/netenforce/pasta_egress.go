package netenforce

import (
	"fmt"
	"strings"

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
)

func (enforcer Enforcer) preparePasta(cfg schema.AppConfig, opt options.HostOptions) (ports.NetworkPlan, error) {
	mac := pastaMAC
	if len(cfg.NetworkMeta.Interfaces) == 1 && cfg.NetworkMeta.Interfaces[0].MacAddress != "" {
		mac = strings.ToLower(cfg.NetworkMeta.Interfaces[0].MacAddress)
	}
	policy, err := preparePastaPolicy(cfg, mac, enforcer.Lookup)
	if err != nil {
		return ports.NetworkPlan{}, err
	}
	rules, err := nftrules.RenderResolved(policy.resolved)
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
		"--infra=true", "--share=ipc,net,uts", "--network", pastaNetwork(policy, mac), "--dns", "none"}
	if len(policy.hosts) == 0 {
		create = append(create, "--no-hosts")
	} else {
		create = append(create, "--hosts-file=none")
		for _, address := range policy.hosts {
			create = append(create, "--add-host", address)
		}
	}
	if cfg.InternalUserMeta.KeepUserID {
		create = append(create, "--userns=keep-id")
	}
	return ports.NetworkPlan{
		Args: []string{"--pod", pod, "--env-host=false", "--http-proxy=false"},
		Steps: []ports.Command{
			{Args: create, Desc: "create private filtered pasta pod"},
			{Args: pastaHelper(pod, helperImage(opt), "sh", "-c", pastaSetup(policy, mac)), Stdin: rules, Desc: "verify pasta interface and lock nft before app"},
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
