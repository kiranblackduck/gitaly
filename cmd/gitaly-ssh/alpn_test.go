package main

import (
	"crypto/tls"
	"fmt"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/client"
	"gitlab.com/gitlab-org/gitaly/v16/internal/cache"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gittest"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/config"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/server"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/service"
	serverservice "gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/service/server"
	"gitlab.com/gitlab-org/gitaly/v16/internal/grpc/backchannel"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testcfg"
	"gitlab.com/gitlab-org/gitaly/v16/internal/x509"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

func TestServerWithEnforceALPNEnabled(t *testing.T) {
	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t)

	// Generate certificate for TLS
	certificate := testhelper.GenerateCertificate(t)
	t.Setenv(x509.SSLCertFile, certificate.CertPath)

	setupDummyServer := func(t *testing.T) (string, func()) {
		logger := testhelper.SharedLogger(t)

		listener, err := net.Listen("tcp", "localhost:0")
		require.NoError(t, err)

		serverCert, err := tls.LoadX509KeyPair(certificate.CertPath, certificate.KeyPath)
		require.NoError(t, err)

		tlsListener := tls.NewListener(listener, &tls.Config{
			Certificates: []tls.Certificate{serverCert},
			NextProtos:   []string{},
		})

		serverAddr := tlsListener.Addr().String()

		srv := grpc.NewServer()

		// Register the server service
		gitalypb.RegisterServerServiceServer(srv, serverservice.NewServer(&service.Dependencies{
			Logger:        logger,
			GitCmdFactory: gittest.NewCommandFactory(t, cfg),
			Cfg:           cfg,
		}))

		go testhelper.MustServe(t, srv, tlsListener)

		return serverAddr, srv.Stop
	}

	setupGitalyServer := func(t *testing.T) (string, func()) {
		listener, err := net.Listen("tcp", "localhost:0")
		require.NoError(t, err)

		cfg.TLS = config.TLS{
			CertPath: certificate.CertPath,
			KeyPath:  certificate.KeyPath,
		}

		serverAddr := listener.Addr().String()
		sf := server.NewGitalyServerFactory(
			cfg,
			testhelper.SharedLogger(t),
			backchannel.NewRegistry(),
			cache.New(cfg, config.NewLocator(cfg), testhelper.SharedLogger(t)),
			nil,
			server.TransactionMiddleware{},
		)
		t.Cleanup(sf.Stop)

		externalServer, err := sf.CreateExternal(true)
		require.NoError(t, err)

		gitalypb.RegisterServerServiceServer(externalServer, serverservice.NewServer(&service.Dependencies{
			Logger:        testhelper.SharedLogger(t),
			GitCmdFactory: gittest.NewCommandFactory(t, cfg),
			Cfg:           cfg,
		}))

		go func() { assert.NoError(t, externalServer.Serve(listener), "failure to serve external gRPC") }()

		return serverAddr, sf.GracefulStop
	}

	callWithDummyClient := func(t *testing.T, serverAddr string) (func(), error) {
		certPool, err := x509.SystemCertPool()
		require.NoError(t, err)

		cert := testhelper.MustReadFile(t, certificate.CertPath)
		ok := certPool.AppendCertsFromPEM(cert)
		require.True(t, ok)

		tlsConfig := &tls.Config{
			RootCAs:    certPool,
			MinVersion: tls.VersionTLS12,
			NextProtos: []string{},
		}

		conn, err := grpc.NewClient(
			serverAddr,
			grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)),
		)
		require.NoError(t, err)

		c := gitalypb.NewServerServiceClient(conn)
		_, err = c.ServerInfo(ctx, &gitalypb.ServerInfoRequest{})

		return func() { require.NoError(t, conn.Close()) }, err
	}

	callWithGitalyDialer := func(t *testing.T, serverAddr string) (func(), error) {
		conn, err := client.Dial(fmt.Sprintf("tls://%s", serverAddr), []grpc.DialOption{})
		require.NoError(t, err)

		// Verify connection works by making a simple RPC call
		c := gitalypb.NewServerServiceClient(conn)

		_, err = c.ServerInfo(ctx, &gitalypb.ServerInfoRequest{})

		return func() { require.NoError(t, conn.Close()) }, err
	}

	for _, tc := range []struct {
		desc        string
		setupServer func(*testing.T) (string, func())
		clientCall  func(*testing.T, string) (func(), error)
		errorString string
	}{
		{
			desc:        "Client (No APLN) -> Server (No APLN dummy)",
			setupServer: setupDummyServer,
			clientCall:  callWithDummyClient,
			errorString: "ALPN enforcement",
		},
		{
			desc:        "Client (client.Dial) -> Server (No APLN dummy)",
			setupServer: setupDummyServer,
			clientCall:  callWithGitalyDialer,
			errorString: "",
		},
		{
			desc:        "Client (No APLN) -> Server (Gitaly)",
			setupServer: setupGitalyServer,
			clientCall:  callWithDummyClient,
			errorString: "",
		},
		{
			desc:        "Client (client.Dial) -> Server (Gitaly)",
			setupServer: setupGitalyServer,
			clientCall:  callWithGitalyDialer,
			errorString: "",
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Setenv("GRPC_ENFORCE_ALPN_ENABLED", "1")

			serverAddr, stopServer := tc.setupServer(t)
			defer stopServer()

			closeClient, err := tc.clientCall(t, serverAddr)
			defer closeClient()

			if len(tc.errorString) == 0 {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				require.ErrorContains(t, err, tc.errorString)
			}
		})
	}
}
