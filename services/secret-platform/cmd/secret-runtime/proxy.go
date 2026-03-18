package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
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

	listener, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.ListenAddr, err)
	}
	defer listener.Close()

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
	if tcpConn, ok := dst.(*net.TCPConn); ok {
		_ = tcpConn.CloseWrite()
	} else {
		_ = dst.Close()
	}
	errCh <- err
}
