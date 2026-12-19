package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

func readTermuxNameservers() []string {
	var candidates []string
	if _, err := os.Stat("/etc/resolv.conf"); err == nil {
		return nil // Standard /etc/resolv.conf works natively
	}
	if prefix := strings.TrimSpace(os.Getenv("PREFIX")); prefix != "" {
		candidates = append(candidates, filepath.Join(prefix, "etc", "resolv.conf"))
	}
	candidates = append(candidates, "/data/data/com.termux/files/usr/etc/resolv.conf")

	var servers []string
	for _, p := range candidates {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) >= 2 && fields[0] == "nameserver" {
				ip := fields[1]
				if strings.Contains(ip, ":") && !strings.HasPrefix(ip, "[") {
					ip = "[" + ip + "]"
				}
				servers = append(servers, ip+":53")
			}
		}
		_ = f.Close()
		if len(servers) > 0 {
			return servers
		}
	}
	return []string{"8.8.8.8:53", "1.1.1.1:53"}
}

func buildTermuxTLSConfig() *tls.Config {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	var certFiles []string
	if prefix := strings.TrimSpace(os.Getenv("PREFIX")); prefix != "" {
		certFiles = append(certFiles, filepath.Join(prefix, "etc", "tls", "cert.pem"))
	}
	certFiles = append(certFiles, "/data/data/com.termux/files/usr/etc/tls/cert.pem")
	for _, p := range certFiles {
		if pemBytes, rerr := os.ReadFile(p); rerr == nil && len(pemBytes) > 0 {
			pool.AppendCertsFromPEM(pemBytes)
		}
	}
	return &tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS12,
	}
}

func initTermuxNetwork() (func(ctx context.Context, network, addr string) (net.Conn, error), *tls.Config) {
	baseDialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	nameservers := readTermuxNameservers()
	if len(nameservers) > 0 {
		resolver := &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				var lastErr error
				for _, ns := range nameservers {
					d := net.Dialer{Timeout: 4 * time.Second}
					conn, err := d.DialContext(ctx, network, ns)
					if err == nil {
						return conn, nil
					}
					lastErr = err
				}
				if lastErr != nil {
					return nil, lastErr
				}
				return baseDialer.DialContext(ctx, network, address)
			},
		}
		net.DefaultResolver = resolver
		baseDialer.Resolver = resolver
	}
	tlsCfg := buildTermuxTLSConfig()
	return baseDialer.DialContext, tlsCfg
}

func newAgentHTTPClient(dialFn func(ctx context.Context, network, addr string) (net.Conn, error), tlsCfg *tls.Config) *http.Client {
	transport := &http.Transport{
		DialContext:         dialFn,
		TLSClientConfig:     tlsCfg,
		MaxIdleConns:        8,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   5 * time.Minute,
	}
}

func newAgentWSDialer(dialFn func(ctx context.Context, network, addr string) (net.Conn, error), tlsCfg *tls.Config) *websocket.Dialer {
	return &websocket.Dialer{
		NetDialContext:   dialFn,
		TLSClientConfig:  tlsCfg,
		HandshakeTimeout: 15 * time.Second,
		ReadBufferSize:   65536,
		WriteBufferSize:  65536,
	}
}
