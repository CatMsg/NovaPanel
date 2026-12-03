package service

import (
	"crypto/x509"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestReadTLSMaterialBoundsRegularFiles(t *testing.T) {
	dir := t.TempDir()
	validPath := filepath.Join(dir, "valid.pem")
	if err := os.WriteFile(validPath, []byte("certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readTLSMaterial(validPath); err != nil || string(got) != "certificate" {
		t.Fatalf("readTLSMaterial(valid) = %q, %v", got, err)
	}
	linkPath := filepath.Join(dir, "linked.pem")
	if err := os.Symlink(validPath, linkPath); err != nil {
		t.Fatal(err)
	}
	if got, err := readTLSMaterial(linkPath); err != nil || string(got) != "certificate" {
		t.Fatalf("readTLSMaterial(symlink) = %q, %v", got, err)
	}

	largePath := filepath.Join(dir, "large.pem")
	file, err := os.Create(largePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(largePath, maxTLSMaterialBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := readTLSMaterial(largePath); err == nil {
		t.Fatal("oversized TLS material was accepted")
	}

	directoryPath := filepath.Join(dir, "directory")
	if err := os.Mkdir(directoryPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := readTLSMaterial(directoryPath); err == nil {
		t.Fatal("directory was accepted as TLS material")
	}
}

func TestReadTLSMaterialRejectsDeviceFiles(t *testing.T) {
	devicePath := "/dev/zero"
	info, err := os.Stat(devicePath)
	if err != nil || info.Mode().IsRegular() {
		t.Skip("/dev/zero is unavailable or regular on this platform")
	}
	if _, err := readTLSMaterial(devicePath); err == nil {
		t.Fatal("device file was accepted as TLS material")
	}
}

func TestReadTLSMaterialRejectsFIFOWithoutBlocking(t *testing.T) {
	fifoPath := filepath.Join(t.TempDir(), "tls-material.fifo")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readTLSMaterial(fifoPath); err == nil {
		t.Fatal("FIFO was accepted as TLS material")
	}
}

func TestLoadTLSKeyPairBoundsFilesAndParsesLeaf(t *testing.T) {
	server := httptest.NewTLSServer(nil)
	defer server.Close()

	dir := t.TempDir()
	pair := server.TLS.Certificates[0]
	certPath := filepath.Join(dir, "fullchain.pem")
	keyPath := filepath.Join(dir, "private-key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]})
	keyDER, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	certLink := filepath.Join(dir, "acme-fullchain.pem")
	if err := os.Symlink(certPath, certLink); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadTLSKeyPair(certLink, keyPath)
	if err != nil {
		t.Fatalf("load valid ACME symlink pair: %v", err)
	}
	if loaded.Leaf == nil || len(loaded.Leaf.DNSNames) == 0 {
		t.Fatal("loaded key pair did not expose its parsed leaf certificate")
	}

	for _, test := range []struct {
		name     string
		certPath string
		keyPath  string
	}{
		{name: "oversized certificate", certPath: sparseTLSFile(t, dir, "large-cert.pem"), keyPath: keyPath},
		{name: "oversized private key", certPath: certPath, keyPath: sparseTLSFile(t, dir, "large-key.pem")},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := LoadTLSKeyPair(test.certPath, test.keyPath); err == nil {
				t.Fatal("oversized TLS material was accepted")
			}
		})
	}
}

func sparseTLSFile(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxTLSMaterialBytes+1); err != nil {
		t.Fatal(err)
	}
	return path
}
