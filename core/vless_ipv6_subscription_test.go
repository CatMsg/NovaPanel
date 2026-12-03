package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/util"
	xproxy "golang.org/x/net/proxy"
)

func TestVLESSIPv6SubscriptionLoopback(t *testing.T) {
	probe, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	initHTTPProxyTestDatabase(t)
	echo := startHTTPProxyEchoEndpoints(t)
	tls := makeHTTPProxyTestTLS(t)
	const uuid = "a2cdc14a-4c54-4781-9c14-3736bc1e8945"
	server := map[string]any{"type": "vless", "tag": "vless-ipv6", "listen": "::1", "listen_port": port,
		"users":     []any{map[string]any{"name": httpProxyTestUser, "uuid": uuid}},
		"tls":       map[string]any{"enabled": true, "certificate_path": tls.certificatePath, "key_path": tls.keyPath},
		"transport": map[string]any{"type": "ws", "path": "/ws"}}
	startHTTPProxyTestCore(t, marshalHTTPProxyTestConfig(map[string]any{"inbounds": []any{server}, "outbounds": []any{map[string]any{"type": "direct", "tag": "direct"}}, "route": map[string]any{"final": "direct"}}))
	addr, _ := json.Marshal([]map[string]any{{"server": "::1", "server_port": port, "remark": "ipv6"}})
	inbound := &model.Inbound{Type: "vless", Tag: "vless-ipv6", TlsId: 1, Tls: &model.Tls{Server: json.RawMessage(`{"enabled":true,"server_name":"localhost"}`), Client: json.RawMessage(`{}`)}, Addrs: addr, Options: json.RawMessage(`{"transport":{"type":"ws","path":"/ws"}}`)}
	links := util.LinkGenerator(json.RawMessage(`{"vless":{"uuid":"`+uuid+`"}}`), inbound, "localhost")
	if len(links) != 1 {
		t.Fatalf("generated %d links", len(links))
	}
	outbound, _, err := util.GetOutbound(links[0], 0)
	if err != nil {
		t.Fatalf("parse generated link: %v", err)
	}
	(*outbound)["tag"] = "proxy"
	clientTLS, _ := (*outbound)["tls"].(map[string]interface{})
	clientTLS["certificate_path"] = tls.rootPath
	client := startHTTPProxyTestBox(t, marshalHTTPProxyTestConfig(map[string]any{"outbounds": []any{*outbound}, "route": map[string]any{"final": "proxy"}}))
	proxy, ok := client.Outbound().Outbound("proxy")
	if !ok {
		t.Fatal("VLESS outbound missing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	conn, err := proxy.DialContext(ctx, "tcp", socksaddrForTest(t, echo.tcpAddress))
	if err != nil {
		t.Fatalf("dial through IPv6 VLESS: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte("ipv6-vless")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len("ipv6-vless"))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "ipv6-vless" {
		t.Fatalf("response %q: %v", got, err)
	}
	if binary := os.Getenv("NOVAPANEL_MIHOMO_TEST_BINARY"); binary != "" {
		t.Run("mihomo", func(t *testing.T) {
			proxyAddr := reserveLoopbackPort(t)
			proxyPort := portFromAddress(t, proxyAddr)
			transport, _ := (*outbound)["transport"].(map[string]interface{})
			config := fmt.Sprintf("socks-port: %d\nbind-address: 127.0.0.1\nipv6: true\nmode: rule\nlog-level: debug\nproxies:\n  - name: ipv6-vless\n    type: vless\n    server: %q\n    port: %d\n    uuid: %q\n    tls: true\n    servername: localhost\n    skip-cert-verify: true\n    network: ws\n    ws-opts:\n      path: %q\nrules:\n  - MATCH,ipv6-vless\n", proxyPort, (*outbound)["server"], port, uuid, transport["path"])
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			if err := os.WriteFile(path, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(binary, "-d", dir, "-f", path)
			logPath := filepath.Join(dir, "mihomo.log")
			logFile, err := os.Create(logPath)
			if err != nil {
				t.Fatal(err)
			}
			defer logFile.Close()
			cmd.Stdout, cmd.Stderr = logFile, logFile
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
			waitHTTPProxyCondition(t, 15*time.Second, func() bool {
				c, e := net.DialTimeout("tcp", proxyAddr, 150*time.Millisecond)
				if e != nil {
					return false
				}
				_ = c.Close()
				return true
			})
			time.Sleep(200 * time.Millisecond)
			dialer, err := xproxy.SOCKS5("tcp", proxyAddr, nil, xproxy.Direct)
			if err != nil {
				t.Fatal(err)
			}
			c, err := dialer.Dial("tcp", echo.tcpAddress)
			if err != nil {
				t.Fatalf("Mihomo dial: %v", err)
			}
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(8 * time.Second))
			if _, err := c.Write([]byte("mihomo-ipv6")); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, len("mihomo-ipv6"))
			if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "mihomo-ipv6" {
				output, _ := os.ReadFile(logPath)
				t.Fatalf("Mihomo response %q: %v; logs: %s", buf, err, output)
			}
		})
	}
}
