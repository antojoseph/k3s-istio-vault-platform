package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"

	"github.com/antojoseph/k3s-istio-vault-platform/services/secret-platform/internal/spiffeutil"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

func runTCPProxy(ctx context.Context, source *workloadapi.X509Source) error {
	cfg := loadTCPProxyConfig()
	switch cfg.Mode {
	case "client":
		return runClientTCPProxy(ctx, source, cfg)
	case "server":
		return runServerTCPProxy(ctx, source, cfg)
	default:
		return fmt.Errorf("unsupported PROXY_MODE %q", cfg.Mode)
	}
}

func runClientTCPProxy(ctx context.Context, source *workloadapi.X509Source, cfg tcpProxyConfig) error {
	if strings.TrimSpace(cfg.UpstreamSPIFFEID) == "" {
		return fmt.Errorf("PROXY_UPSTREAM_SPIFFE_ID is required in client mode")
	}
	authorizer, err := spiffeutil.AuthorizerForStrings([]string{cfg.UpstreamSPIFFEID})
	if err != nil {
		return err
	}

	listener, cleanup, err := listenProxy(cfg.ListenNetwork, cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen on %s (%s): %w", cfg.ListenAddr, cfg.ListenNetwork, err)
	}
	defer listener.Close()
	defer cleanup()

	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()

	tlsConfig := tlsconfig.MTLSClientConfig(source, source, authorizer)
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("accept client proxy connection: %w", err)
		}
		go func(localConn net.Conn) {
			if err := proxyClientConnection(localConn, cfg.UpstreamAddr, tlsConfig); err != nil {
				log.Printf("tcp proxy client connection failed: %v", err)
			}
		}(conn)
	}
}

func runServerTCPProxy(ctx context.Context, source *workloadapi.X509Source, cfg tcpProxyConfig) error {
	if cfg.ListenNetwork != "" && cfg.ListenNetwork != "tcp" {
		return fmt.Errorf("server proxy requires PROXY_LISTEN_NETWORK=tcp, got %q", cfg.ListenNetwork)
	}
	authorizer, err := spiffeutil.AuthorizerForStrings(cfg.AllowedSPIFFEIDs)
	if err != nil {
		return err
	}

	tlsConfig := tlsconfig.MTLSServerConfig(source, source, authorizer)
	listener, err := tls.Listen("tcp", cfg.ListenAddr, tlsConfig)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.ListenAddr, err)
	}
	defer listener.Close()

	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()

	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("accept server proxy connection: %w", err)
		}
		go func(remoteConn net.Conn) {
			if err := proxyServerConnection(remoteConn, cfg.UpstreamAddr); err != nil {
				log.Printf("tcp proxy server connection failed: %v", err)
			}
		}(conn)
	}
}

func listenProxy(network, addr string) (net.Listener, func(), error) {
	switch network {
	case "", "tcp":
		listener, err := net.Listen("tcp", addr)
		return listener, func() {}, err
	case "unix":
		if err := os.Remove(addr); err != nil && !os.IsNotExist(err) {
			return nil, nil, err
		}
		listener, err := net.Listen("unix", addr)
		if err != nil {
			return nil, nil, err
		}
		if err := os.Chmod(addr, 0o660); err != nil {
			_ = listener.Close()
			_ = os.Remove(addr)
			return nil, nil, err
		}
		return listener, func() {
			_ = os.Remove(addr)
		}, nil
	default:
		return nil, nil, fmt.Errorf("unsupported PROXY_LISTEN_NETWORK %q", network)
	}
}

func proxyClientConnection(localConn net.Conn, upstreamAddr string, tlsConfig *tls.Config) error {
	defer localConn.Close()

	remoteConn, err := tls.Dial("tcp", upstreamAddr, tlsConfig)
	if err != nil {
		return fmt.Errorf("dial upstream %s: %w", upstreamAddr, err)
	}
	defer remoteConn.Close()

	return copyBidirectional(localConn, remoteConn)
}

func proxyServerConnection(remoteConn net.Conn, upstreamAddr string) error {
	defer remoteConn.Close()

	localConn, err := net.Dial("tcp", upstreamAddr)
	if err != nil {
		return fmt.Errorf("dial upstream %s: %w", upstreamAddr, err)
	}
	defer localConn.Close()

	return copyBidirectional(remoteConn, localConn)
}

func copyBidirectional(left, right net.Conn) error {
	errCh := make(chan error, 2)
	go copyOneWay(errCh, left, right)
	go copyOneWay(errCh, right, left)

	var firstErr error
	for range 2 {
		if err := <-errCh; err != nil && firstErr == nil && err != io.EOF {
			firstErr = err
		}
	}
	return firstErr
}

func copyOneWay(errCh chan<- error, dst, src net.Conn) {
	_, err := io.Copy(dst, src)
	switch conn := dst.(type) {
	case *net.TCPConn:
		_ = conn.CloseWrite()
	case *net.UnixConn:
		_ = conn.CloseWrite()
	default:
		_ = dst.Close()
	}
	errCh <- err
}
