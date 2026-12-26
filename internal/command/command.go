package command

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"syscall"

	"github.com/Crank-Git/epochalypse/internal/service"
)

// Run returns the exit code for the command arguments.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "readiness":
			return runReadiness(args[1:], stdout, stderr)
		case "backup":
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return runBackup(ctx, args, stdout, stderr)
		case "owner":
			return runOwner(args, stdout, stderr)
		case "token":
			return runToken(args, stdout, stderr)
		case "window":
			return runWindow(args, stdout, stderr)
		case "countdown":
			return runCountdown(args, stdout, stderr)
		case "switch":
			return runSwitch(args, stdout, stderr)
		case "capsule":
			return runCapsule(args, stdout, stderr)
		case "lab":
			return runLab(args, stdout, stderr)
		case "status", "demo", "clean-demo":
			return runFoundation(args, stdout, stderr)
		case "server", "dns", "agent":
			return runRuntime(args, stdout, stderr)
		}
	}
	return runHelp(args, stdout, stderr)
}

func runRuntime(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if args[0] == "agent" && len(args) > 1 && slices.Contains([]string{"serve", "initialize"}, args[1]) {
		return runAgentRuntime(ctx, args, stdout, stderr)
	}
	return runService(ctx, args, stderr)
}

func runHelp(args []string, stdout, stderr io.Writer) int {
	if len(args) > 1 || (len(args) == 1 && !slices.Contains([]string{"help", "-h", "--help"}, args[0])) {
		if _, err := fmt.Fprintln(stderr, "invalid command: use epochalypse help"); err != nil {
			return 1
		}
		return 2
	}
	if _, err := fmt.Fprintln(stdout, "Usage: epochalypse <command> [flags]\n\nCommands:\n  backup      Encrypt or restore stopped main-service state\n  help        Show command help\n  owner       Create or recover the local owner\n  token       Create, list, or revoke scoped tokens with host access\n  window      Create or inspect signed windows offline\n  switch      Create, arm, or export a switch with owner-local tools\n  countdown   Create or inspect absolute events offline\n  capsule     Create or publish local capsule content\n  lab         Verify an explicit public DNSSEC anchor\n  server      Start the web server\n  dns         Start the local DNS scaffold\n  agent       Initialize or serve an agent; retain the local scaffold\n  readiness   Verify an operator deployment inventory\n  status      Verify a deployed commit\n  demo        Create synthetic fixtures\n  clean-demo  Remove the explicit demo namespace"); err != nil {
		return 1
	}
	return 0
}

func envDefault(name, fallback string) string {
	if value, ok := os.LookupEnv(name); ok {
		return value
	}
	return fallback
}

// uploadLimit lets the environment override the fallback, as it does for the other process settings.
func uploadLimit(fallback int) (int, error) {
	value, ok := os.LookupEnv("EPOCHALYPSE_MAX_UPLOAD_BYTES")
	if !ok {
		return fallback, nil
	}
	limit, err := strconv.Atoi(value)
	if err != nil || limit < 1 {
		return 0, errors.New("EPOCHALYPSE_MAX_UPLOAD_BYTES requires a positive whole number of bytes")
	}
	return limit, nil
}

func runService(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", envDefault("EPOCHALYPSE_CONFIG", "config/local.json"), "Path to the version 1 local configuration")
	config := service.Config{Mode: args[0]}
	flags.StringVar(&config.Environment, "environment", envDefault("EPOCHALYPSE_ENV", "lab"), "lab or production")
	flags.StringVar(&config.HTTPAddr, "http-addr", envDefault("EPOCHALYPSE_HTTP_ADDR", "127.0.0.1:8080"), "HTTP listen address")
	flags.StringVar(&config.DNSAddr, "dns-addr", envDefault("EPOCHALYPSE_DNS_ADDR", "127.0.0.1:1053"), "TCP and UDP DNS listen address")
	flags.StringVar(&config.StateDir, "state-dir", envDefault("EPOCHALYPSE_STATE_DIR", "var/state"), "State directory")
	flags.StringVar(&config.AgentID, "agent-id", os.Getenv("EPOCHALYPSE_AGENT_ID"), "Local agent identity")
	flags.BoolVar(&config.LocalLab, "local-lab", false, "Permit owner HTTP access on a loopback address")
	flags.StringVar(&config.TLSCert, "tls-cert", "", "TLS certificate file")
	flags.StringVar(&config.TLSKey, "tls-key", "", "TLS private key file")
	flags.StringVar(&config.Zone, "zone", "", "Dedicated experimental zone")
	flags.StringVar(&config.KeyFile, "key-file", os.Getenv("EPOCHALYPSE_KEY_FILE"), "Protected BIND private key file")
	flags.StringVar(&config.CountdownZone, "countdown-zone", "", "Dedicated countdown zone")
	flags.StringVar(&config.CountdownKeyFile, "countdown-key-file", os.Getenv("EPOCHALYPSE_COUNTDOWN_KEY_FILE"), "Protected countdown private key file")
	flags.StringVar(&config.NameServer, "nameserver", "", "Canonical nameserver outside the experimental zone")
	flags.StringVar(&config.PublicURL, "public-url", os.Getenv("EPOCHALYPSE_PUBLIC_URL"), "Public HTTPS origin outside the experimental zone")
	maxObjects := flags.String("max-objects", envDefault("EPOCHALYPSE_MAX_OBJECTS", "100"), "Maximum retained content objects")
	maxBytes := flags.String("quota-bytes", envDefault("EPOCHALYPSE_QUOTA_BYTES", "1073741824"), "Maximum retained content bytes and pending reservations")
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "service commands accept flags only")
		return 2
	}
	limits, err := parseWindowLimits(*maxObjects, *maxBytes)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	config.WindowLimits = &limits
	settings, err := service.ReadSettings(*configPath)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if config.Zone == "" {
		config.Zone = settings.Zone
	}
	if config.CountdownZone == "" {
		config.CountdownZone = settings.CountdownZone
	}
	if config.NameServer == "" {
		config.NameServer = settings.NameServer
	}
	if config.PublicURL == "" {
		config.PublicURL = settings.PublicURL
	}
	config.Resolvers = settings.Resolvers
	config.CapsulePlaintextLimit, err = uploadLimit(settings.CapsulePlaintextLimit)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	if err := service.Serve(ctx, config, func(service.Addresses) {}); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
