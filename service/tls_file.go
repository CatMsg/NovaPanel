package service

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"

	"github.com/CatMsg/NovaPanel/internal/safefile"
)

const maxTLSMaterialBytes = 1 << 20

// LoadTLSKeyPair loads panel and subscription certificates without allowing
// configured paths to make startup or installer health checks read unbounded
// data or special files. Symlinks are intentionally followed for ACME certs.
func LoadTLSKeyPair(certPath, keyPath string) (tls.Certificate, error) {
	certPEM, err := readTLSMaterial(certPath)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("read TLS certificate: %w", err)
	}
	keyPEM, err := readTLSMaterial(keyPath)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("read TLS private key: %w", err)
	}

	certificate, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, err
	}
	if len(certificate.Certificate) > 0 {
		certificate.Leaf, err = x509.ParseCertificate(certificate.Certificate[0])
		if err != nil {
			return tls.Certificate{}, err
		}
	}
	return certificate, nil
}

func readTLSMaterial(path string) ([]byte, error) {
	data, err := safefile.ReadRegularFile(path, maxTLSMaterialBytes)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("TLS material must be between 1 byte and %d bytes", maxTLSMaterialBytes)
	}
	return data, nil
}
