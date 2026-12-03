package service

import (
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/CatMsg/NovaPanel/internal/safefile"
)

func detectFirewallBackend() string {
	backend, err := detectFirewallBackendDetailed()
	if err != nil {
		return "unknown"
	}
	return backend
}

func detectFirewallBackendDetailed() (string, error) {
	if commandExists("ufw") {
		output, err := runCommandOutput(5*time.Second, "ufw", "status")
		if err != nil {
			return "", fmt.Errorf("read UFW status: %w", err)
		}
		switch parseUFWStatus(string(output)) {
		case "active":
			return "UFW", nil
		case "inactive":
			// Keep compatibility with installations that explicitly disabled UFW.
		default:
			return "", fmt.Errorf("unable to determine UFW status: %s", strings.TrimSpace(string(output)))
		}
	}
	if commandExists("iptables") || commandExists("ip6tables") {
		return "iptables", nil
	}
	if commandExists("nft") {
		return "nftables", nil
	}
	return "unknown", nil
}

func ensureFirewallBackend() (string, error) {
	backend, err := detectFirewallBackendDetailed()
	if err != nil {
		return "", err
	}
	if backend != "unknown" {
		return backend, nil
	}

	if err := installFirewallBackend(); err != nil {
		return "", err
	}

	backend, err = detectFirewallBackendDetailed()
	if err != nil {
		return "", err
	}
	if backend == "unknown" {
		return "", fmt.Errorf("firewall backend still unavailable after installation")
	}

	return backend, nil
}

func parseUFWStatus(output string) string {
	for _, line := range strings.Split(output, "\n") {
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "status: active":
			return "active"
		case "status: inactive":
			return "inactive"
		}
	}
	return "unknown"
}

func commandExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func installFirewallBackend() error {
	release, err := osReleaseID()
	if err != nil {
		return err
	}

	run := func(name string, args ...string) error {
		_, err := runCommandOutput(30*time.Second, name, args...)
		return formatExternalCommandError(fmt.Sprintf("%s %s failed", name, strings.Join(args, " ")), err)
	}

	switch release {
	case "centos", "almalinux", "rocky", "oracle":
		if err := run("yum", "install", "-y", "-q", "iptables"); err == nil {
			return nil
		}
		return run("yum", "install", "-y", "-q", "nftables")
	case "fedora":
		if err := run("dnf", "install", "-y", "-q", "iptables"); err == nil {
			return nil
		}
		return run("dnf", "install", "-y", "-q", "nftables")
	case "arch", "manjaro", "parch":
		if err := run("pacman", "-S", "--noconfirm", "--needed", "iptables"); err == nil {
			return nil
		}
		return run("pacman", "-S", "--noconfirm", "--needed", "nftables")
	case "opensuse-tumbleweed":
		if err := run("zypper", "-q", "install", "-y", "iptables"); err == nil {
			return nil
		}
		return run("zypper", "-q", "install", "-y", "nftables")
	default:
		if err := run("apt-get", "install", "-y", "-q", "iptables"); err == nil {
			return nil
		}
		return run("apt-get", "install", "-y", "-q", "nftables")
	}
}

func osReleaseID() (string, error) {
	for _, file := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		data, err := safefile.ReadRegularFile(file, 1<<20)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "ID=") {
				id := strings.TrimSpace(strings.TrimPrefix(line, "ID="))
				id = strings.Trim(id, `"`)
				if id != "" {
					return id, nil
				}
			}
		}
	}
	return "", fmt.Errorf("unable to determine os release id")
}
