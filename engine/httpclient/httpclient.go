// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package httpclient builds outbound HTTPS clients that trust the system
// roots plus an optional PEM bundle (a private CA in front of the hub or the
// identity provider, e.g. platform.ingress.tls with a homelab CA).
//
// Boundary: engine package; must never import product/... (ADR-0001).
package httpclient

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"os"
	"time"
)

func New(caFile string) (*http.Client, error) {
	tc, err := TLSConfig(caFile)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tc
	return &http.Client{Transport: tr, Timeout: 30 * time.Second}, nil
}

// TLSConfig trusts the system roots plus caFile (if set); also used for SMTP.
func TLSConfig(caFile string) (*tls.Config, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if caFile != "" {
		pemData, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("CA bundle: %w", err)
		}
		if !pool.AppendCertsFromPEM(pemData) {
			return nil, fmt.Errorf("CA bundle %s has no certificates", caFile)
		}
	}
	return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, nil
}
