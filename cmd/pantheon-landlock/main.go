package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/janpuc/pantheon/internal/sandboxsec"
)

type pathListFlag []string

func (p *pathListFlag) String() string {
	return strings.Join(*p, ",")
}

func (p *pathListFlag) Set(val string) error {
	v := strings.TrimSpace(val)
	if v == "" {
		return fmt.Errorf("path cannot be empty")
	}
	*p = append(*p, v)
	return nil
}

func parseCLI(args []string, stderr io.Writer) (sandboxsec.LandlockPolicy, []string, error) {
	fs := flag.NewFlagSet("pantheon-landlock", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		roPaths    pathListFlag
		rwPaths    pathListFlag
		strict     bool
		noDefaults bool
	)
	fs.Var(&roPaths, "ro", "add a read-only path (repeatable)")
	fs.Var(&rwPaths, "rw", "add a read-write path (repeatable)")
	fs.BoolVar(&strict, "strict", true, "exit non-zero if kernel Landlock confinement fails or is unavailable")
	fs.BoolVar(&noDefaults, "no-defaults", false, "do not include DefaultWorkerPolicy paths")

	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: pantheon-landlock [--ro /path]... [--rw /path]... [--strict] [--no-defaults] -- <cmd> [args...]")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return sandboxsec.LandlockPolicy{}, nil, err
	}
	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		fs.Usage()
		return sandboxsec.LandlockPolicy{}, nil, fmt.Errorf("missing command")
	}

	var policy sandboxsec.LandlockPolicy
	if !noDefaults {
		policy = sandboxsec.DefaultWorkerPolicy()
	}
	policy.ReadOnlyPaths = append(policy.ReadOnlyPaths, roPaths...)
	policy.ReadWritePaths = append(policy.ReadWritePaths, rwPaths...)
	policy.Strict = strict

	return policy, cmdArgs, nil
}

func main() {
	policy, cmdArgs, err := parseCLI(os.Args[1:], os.Stderr)
	if err != nil {
		if err == flag.ErrHelp {
			os.Exit(0)
		}
		os.Exit(2)
	}

	binPath, err := exec.LookPath(cmdArgs[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "pantheon-landlock: resolve %q: %v\n", cmdArgs[0], err)
		os.Exit(127)
	}

	_, applied, err := sandboxsec.ApplyLandlock(policy)
	if err != nil {
		if policy.Strict {
			fmt.Fprintf(os.Stderr, "pantheon-landlock: %v\n", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "pantheon-landlock: kernel landlock unavailable (%v), running unconfined\n", err)
	} else if !applied {
		if policy.Strict {
			fmt.Fprintln(os.Stderr, "pantheon-landlock: kernel landlock unavailable")
			os.Exit(1)
		}
		fmt.Fprintln(os.Stderr, "pantheon-landlock: kernel landlock unavailable, running unconfined")
	}

	os.Exit(execTarget(binPath, cmdArgs))
}
