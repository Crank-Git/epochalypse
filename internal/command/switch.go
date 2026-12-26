package command

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Crank-Git/epochalypse/internal/installation"
	"github.com/Crank-Git/epochalypse/internal/switches"
	"github.com/Crank-Git/epochalypse/internal/window"
)

func runSwitch(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 {
		_, _ = fmt.Fprintln(stderr, "use switch create, prepare, status, delete, arm, checkin, export, or recover")
		return 2
	}
	if args[1] == "create" || args[1] == "prepare" {
		if err := refuseProductionSwitch(); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
	}
	switch args[1] {
	case "prepare":
		return runSwitchPrepare(args[2:], stdout, stderr)
	case "arm":
		return runSwitchArm(args[2:], stdout, stderr)
	case "checkin":
		return runSwitchCheckin(args[2:], stdout, stderr)
	case "export":
		return runSwitchExport(args[2:], stdout, stderr)
	case "recover":
		return runSwitchRecover(args[2:], stdout, stderr)
	case "create", "status", "delete":
		if args[1] == "status" && usesClientJournal(args[2:]) {
			return runSwitchJournalStatus(args[2:], stdout, stderr)
		}
		return runSwitchRecord(args, stdout, stderr)
	default:
		_, _ = fmt.Fprintln(stderr, "use switch create, prepare, status, delete, arm, checkin, export, or recover")
		return 2
	}
}

// refuseProductionSwitch blocks new switch authority only.
// An existing switch keeps each other command, because a refused check-in causes an early release.
func refuseProductionSwitch() error {
	if envDefault("EPOCHALYPSE_ENV", "lab") != "production" {
		return nil
	}
	return errors.New("production switch use is disabled until the maintainer accepts it under ADR 0013")
}

func usesClientJournal(args []string) bool {
	for _, arg := range args {
		if arg == "--journal" || strings.HasPrefix(arg, "--journal=") {
			return true
		}
	}
	return false
}

func runSwitchRecord(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("switch "+args[1], flag.ContinueOnError)
	flags.SetOutput(stderr)
	state := flags.String("state-dir", envDefault("EPOCHALYPSE_STATE_DIR", "var/state"), "State directory; stop the main server first")
	var id, confirm string
	intervalSeconds := switches.DefaultIntervalSeconds
	graceSeconds := switches.DefaultGraceSeconds
	objects, quota := "100", "1073741824"
	if args[1] == "create" {
		retentionFlags(flags, &objects, &quota)
		flags.Int64Var(&intervalSeconds, "interval-seconds", intervalSeconds, "Check-in interval in seconds")
		flags.Int64Var(&graceSeconds, "grace-seconds", graceSeconds, "Grace after the deadline in seconds")
	} else {
		flags.StringVar(&id, "id", "", "Switch identifier")
	}
	if args[1] == "delete" {
		flags.StringVar(&confirm, "confirm", "", "Repeat the exact identifier; deletion stops no agent")
	}
	if err := flags.Parse(args[2:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 || (args[1] != "create" && id == "") || (args[1] == "delete" && confirm != id) {
		_, _ = fmt.Fprintln(stderr, "provide switch fields with flags only; repeat the identifier in --confirm to delete")
		return 2
	}
	limits, err := parseWindowLimits(objects, quota)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	input := switches.Input{}
	if args[1] == "create" {
		input.IntervalSeconds = &intervalSeconds
		input.GraceSeconds = &graceSeconds
	}
	record, err := executeSwitch(*state, id, input, limits)
	if err == nil && args[1] == "delete" {
		err = deleteSwitch(*state, id, confirm)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(record); err != nil {
		return 1
	}
	return 0
}

func deleteSwitch(directory, id, confirm string) error {
	db, err := installation.Open(directory, installation.DefaultLimits())
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	store, err := switches.Attach(db)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	return store.Delete(context.Background(), id, confirm)
}

func executeSwitch(directory, id string, input switches.Input, limits window.Limits) (switches.Record, error) {
	db, err := installation.Open(directory, installation.Limits(limits))
	if err != nil {
		return switches.Record{}, err
	}
	defer func() { _ = db.Close() }()
	store, err := switches.Attach(db)
	if err != nil {
		return switches.Record{}, err
	}
	defer func() { _ = store.Close() }()
	if id != "" {
		return store.Get(id)
	}
	return store.Create(context.Background(), input, time.Now())
}
