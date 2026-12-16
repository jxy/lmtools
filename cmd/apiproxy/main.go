package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"lmtools/internal/auth"
	"lmtools/internal/constants"
	"lmtools/internal/logger"
	"lmtools/internal/providerconfig"
	"lmtools/internal/providers"
	"lmtools/internal/proxy"
	"lmtools/internal/version"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

type repeatableStringFlag []string

func (f *repeatableStringFlag) String() string {
	if f == nil {
		return ""
	}
	return strings.Join(*f, ",")
}

func (f *repeatableStringFlag) Set(value string) error {
	*f = append(*f, value)
	return nil
}

const bytesPerMB int64 = 1024 * 1024

// defaultMaxRequestBodySizeMB is the -max-request-body-size default in the MB
// the flag is expressed in. The flag registration and the usage text both read
// it, so the help cannot quote a limit the server does not enforce.
const defaultMaxRequestBodySizeMB = constants.DefaultMaxRequestBodySize / bytesPerMB

func requestBodyLimitBytes(megabytes int64) (int64, error) {
	if megabytes <= 0 || megabytes > math.MaxInt64/bytesPerMB {
		return 0, fmt.Errorf("-max-request-body-size must be between 1 and %d MB", int64(math.MaxInt64)/bytesPerMB)
	}
	return megabytes * bytesPerMB, nil
}

func printUsage(out io.Writer) {
	fmt.Fprintf(out, `Usage: %s [options]

apiproxy is an HTTP proxy server that provides an Anthropic-compatible API interface 
for Anthropic, OpenAI, Google, and Argo providers.

Server Options:
  -host string               Host to bind the server to (default: "127.0.0.1")
  -port int                  Port to bind (0 selects a free port, default: 8082)
  -client-key-file string    Require this separate key for incoming requests
  -client-api string         Restrict clients to stateless messages or responses and model discovery
  -require-ssh-forward       Verify the operator owns the SSH peer on each provider connection
  -sessions-dir string       Stateful Responses API sessions directory
                            (default: ~/.apiproxy/sessions)

Provider Options:
  -provider string           Provider: argo, anthropic, openai, google (default: "argo")
  -provider-url string       Custom URL for the selected provider (overrides default)
  -api-key-file string       Path to file containing API key for the selected provider
                            (required for openai/google/anthropic unless using custom URL;
                             also accepted for argo)
  -argo-user string          Argo user/API key (optional if -api-key-file is provided)
  -argo-dev                  Use the Argo dev environment instead of prod
  -argo-test                 Use the Argo test environment instead of prod
  -argo-legacy               Use legacy Argo /api/v1/resource chat endpoints
  -chat-completions          Convert /v1/responses requests to chat completions
                            instead of forwarding them to the provider's own
                            Responses API, which openai and argo gpt* models
                            get by default
  -anthropic-bearer          With -provider anthropic, also send the API key as
                            Authorization: Bearer (the ALCF inference gateway
                            requires it)
  -models-url string         URL of the provider's model list for /v1/models, in
                            place of the one -provider-url implies (for an ALCF
                            cluster, .../resource_server/<cluster>/models)

Model Options:
  -model-map REGEX=MODEL     Map matching request models to a backend model
                             (repeatable, first match wins)

Request Options:
  -max-request-body-size int Maximum request body size in MB (default: %d)
  -strip-encrypted-reasoning
                            Strip unusable encrypted reasoning state from direct
                            Responses requests (recovery mode)

Logging Options:
  -log-level string          Log level: DEBUG, INFO, WARN, ERROR (default: "INFO")
  -log-attempts              Log individual provider attempts at INFO
  -log-format string         Log format: text, json (default: "text")

Other Options:
  -version                   Print version information and exit

Examples:
  # Start proxy with Argo provider
  %s -argo-user myuser

  # Start proxy with Anthropic provider
  %s -provider anthropic -api-key-file ~/.anthropic-key

  # Start proxy with OpenAI provider
  %s -provider openai -api-key-file ~/.openai-key

  # Start proxy with Google provider
  %s -provider google -api-key-file ~/.google-key

  # Start proxy with custom provider URL (no API key required)
  %s -provider openai -provider-url http://localhost:11434/v1

  # Start proxy on custom port with debug logging
  %s -port 8080 -log-level DEBUG -argo-user myuser
`,
		os.Args[0],
		defaultMaxRequestBodySizeMB,
		os.Args[0], os.Args[0], os.Args[0], os.Args[0], os.Args[0], os.Args[0])
}

// commandLine holds what apiproxy's flags set.
type commandLine struct {
	host              string
	port              int
	clientKeyFile     string
	clientAPI         string
	requireSSHForward bool

	// Configuration
	providerOpts            providerconfig.Options
	modelMapSpecs           repeatableStringFlag
	maxRequestBodySize      int64
	sessionsDir             string
	stripEncryptedReasoning bool

	// Logging
	logLevel    string
	logFormat   string
	logAttempts bool

	showVersion bool
}

// registerFlags defines apiproxy's flags. printUsage lists them by hand, so
// TestUsageListsEveryFlag compares the two.
func registerFlags(fs *flag.FlagSet, c *commandLine) {
	// Server flags
	fs.StringVar(&c.host, "host", "127.0.0.1", "Host to bind the server to")
	fs.IntVar(&c.port, "port", 8082, "Port to bind the server to")

	fs.Func("client-api", "Restrict clients to messages or responses", func(api string) error {
		if api != "messages" && api != "responses" {
			return fmt.Errorf("expected messages or responses")
		}
		c.clientAPI = api
		return nil
	})
	fs.BoolVar(&c.requireSSHForward, "require-ssh-forward", false, "Require a loopback SSH peer owned by this user")
	fs.Func("client-key-file", "Require a separate client key on incoming requests", func(path string) error {
		if strings.TrimSpace(path) == "" {
			return fmt.Errorf("expected a client key file path")
		}
		c.clientKeyFile = path
		return nil
	})

	// Configuration flags
	providerconfig.RegisterFlags(fs, &c.providerOpts, providerconfig.Defaults{Provider: constants.ProviderArgo})
	fs.Var(&c.modelMapSpecs, "model-map", "Map matching request models to a backend model as REGEX=MODEL (repeatable, first match wins)")
	fs.Int64Var(&c.maxRequestBodySize, "max-request-body-size", defaultMaxRequestBodySizeMB,
		fmt.Sprintf("Maximum request body size in MB (matches OpenAI's %dMB payload limit)", defaultMaxRequestBodySizeMB))
	fs.StringVar(&c.sessionsDir, "sessions-dir", "", "Stateful Responses API sessions directory (default: ~/.apiproxy/sessions)")
	fs.BoolVar(&c.stripEncryptedReasoning, "strip-encrypted-reasoning", false, "Strip unusable encrypted reasoning state from direct Responses requests (recovery mode)")

	// Logging flags
	fs.StringVar(&c.logLevel, "log-level", "INFO", "Log level (DEBUG, INFO, WARN, ERROR)")
	fs.BoolVar(&c.logAttempts, "log-attempts", false, "log detailed provider attempts at INFO")
	fs.StringVar(&c.logFormat, "log-format", "text", "Log format (text, json)")

	fs.BoolVar(&c.showVersion, "version", false, "Print version information and exit")
}

func main() {
	flag.Usage = func() { printUsage(os.Stderr) }
	var cl commandLine
	registerFlags(flag.CommandLine, &cl)
	flag.Parse()
	if cl.showVersion {
		fmt.Println(version.String("apiproxy"))
		return
	}
	providerOpts := cl.providerOpts
	maxRequestBodySizeBytes, err := requestBodyLimitBytes(cl.maxRequestBodySize)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to validate configuration: %v\n", err)
		os.Exit(1)
	}

	// Read API key from file based on provider
	if err := providerOpts.Normalize(); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to validate configuration: %v\n", err)
		os.Exit(1)
	}
	keyFile, providerKeys, err := loadProviderKeys(providerOpts.Provider, providerOpts.APIKeyFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to load API key file: %v\n", err)
		os.Exit(1)
	}
	if err := providerOpts.ValidateCredentials(providers.ValidationSurfaceProxy, providerKeys); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to validate configuration: %v\n", err)
		os.Exit(1)
	}

	modelMapRules := make([]proxy.ModelMapRule, 0, len(cl.modelMapSpecs))
	for _, spec := range cl.modelMapSpecs {
		rule, err := proxy.ParseModelMapSpec(spec)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Invalid -model-map %q: %v\n", spec, err)
			os.Exit(1)
		}
		modelMapRules = append(modelMapRules, rule)
	}

	// Create configuration from flags
	config := &proxy.Config{
		ClientAPI:               cl.clientAPI,
		RequireSSHForward:       cl.requireSSHForward,
		ProviderKeySet:          providerKeys,
		KeyFile:                 keyFile,
		ArgoUser:                providerOpts.ArgoUser,
		ArgoDev:                 providerOpts.ArgoDev,
		ArgoTest:                providerOpts.ArgoTest,
		ArgoLegacy:              providerOpts.ArgoLegacy,
		ArgoEnv:                 providerOpts.ArgoEnv,
		Provider:                providerOpts.Provider,
		ProviderURL:             providerOpts.ProviderURL,
		ChatCompletions:         providerOpts.ChatCompletions,
		AnthropicBearer:         providerOpts.AnthropicBearer,
		ModelsURL:               providerOpts.ModelsURL,
		StripEncryptedReasoning: cl.stripEncryptedReasoning,
		ModelMapRules:           modelMapRules,
		LogAttempts:             cl.logAttempts,
		MaxRequestBodySize:      maxRequestBodySizeBytes,
		SessionsDir:             cl.sessionsDir,
	}

	// Validate configuration
	if err := config.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to validate configuration: %v\n", err)
		os.Exit(1)
	}

	// Configure logging
	if err := logger.InitializeWithOptions(
		logger.WithLevel(cl.logLevel),
		logger.WithFormat(cl.logFormat),
		logger.WithStderr(true),
		logger.WithFile(false),
		logger.WithComponent("apiproxy"),
	); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to initialize logger: %v\n", err)
	}

	// Create and configure server
	server, err := proxy.NewServer(config)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to create server: %v\n", err)
		os.Exit(1)
	}

	// Authenticate before middleware logs the client request. Only the
	// configured provider credential belongs on the upstream request.
	if cl.clientKeyFile != "" {
		key, err := auth.ReadKeyFile(cl.clientKeyFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to load client key: %v\n", err)
			os.Exit(1)
		}
		server = auth.RequireClientKey(server, key)
	}

	httpServer := &http.Server{
		Addr:         net.JoinHostPort(cl.host, fmt.Sprint(cl.port)),
		Handler:      server,
		ReadTimeout:  15 * time.Minute,
		WriteTimeout: 15 * time.Minute,
		IdleTimeout:  60 * time.Second,
	}

	// Bind before announcing readiness. Port zero lets a local runner
	// obtain a free port without reserving and then releasing it first.
	listener, err := net.Listen("tcp", httpServer.Addr)
	if err != nil {
		logger.GetLogger().Errorf("Failed to start server: %v", err)
		os.Exit(1)
	}
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	logger.GetLogger().Infof("Starting API proxy server on %s", listener.Addr())
	go func() {
		if err := httpServer.Serve(listener); err != nil && err != http.ErrServerClosed {
			logger.GetLogger().Errorf("Failed to serve requests: %v", err)
			os.Exit(1)
		}
	}()
	<-quit

	// No request context available during shutdown
	logger.GetLogger().Infof("Shutting down server...")

	// Graceful shutdown with timeout
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(ctx); err != nil {
		// No request context available during shutdown
		logger.GetLogger().Errorf("Server forced to shutdown: %v", err)
	}

	// No request context available during shutdown
	logger.GetLogger().Infof("Server exited")
}

// loadProviderKeys reads the -api-key-file key. The proxy reads the file again
// whenever it changes, so `alcfauth token -watch` can renew a running proxy's
// token.
func loadProviderKeys(preferredProvider, apiKeyFile string) (*auth.KeyFile, auth.ProviderKeySet, error) {
	if apiKeyFile == "" {
		return nil, auth.ProviderKeySet{}, nil
	}
	keyFile, err := auth.OpenKeyFile(preferredProvider, apiKeyFile, func(err error) {
		logger.GetLogger().Warnf("Keeping the previous API key, since the key file could not be read again: %v", err)
	})
	if err != nil {
		return nil, auth.ProviderKeySet{}, err
	}
	return keyFile, keyFile.Key().Set(), nil
}
