package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

type grant struct{ id, root string }

func live(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var project store.Project
	var id string
	var grants []grant
	var opts sourceOptions
	var revokeOnHUP bool
	switch args[0] {
	case "register":
		flags.StringVar(&project.Root, "root", "", "approved worktree root")
		flags.StringVar(&project.Metadata, "metadata", "", "pinned adapter child directory")
		flags.BoolVar(&project.Plain, "plain", false, "approve a non-Git root with metadata")
	case "revoke", "delete":
		flags.StringVar(&id, "worktree", "", "registration to retire")
	case "serve", "preflight":
		flags.Func("grant", "explicitly resume ID=ABSOLUTE_ROOT", func(value string) error {
			id, root, ok := strings.Cut(value, "=")
			if !ok || id == "" || !filepath.IsAbs(root) {
				return errors.New(usage)
			}
			for _, g := range grants {
				if g.id == id {
					return errors.New(usage)
				}
			}
			grants = append(grants, grant{id, root})
			return nil
		})
		flags.BoolVar(&revokeOnHUP, "revoke-on-hup", false, "permanently revoke served registrations on SIGHUP")
		opts.flags(flags)
	default:
		return errors.New(usage)
	}
	if flags.Parse(args[1:]) != nil || flags.NArg() != 0 ||
		args[0] == "register" && !filepath.IsAbs(project.Root) ||
		(args[0] == "revoke" || args[0] == "delete") && id == "" ||
		(args[0] == "serve" || args[0] == "preflight") && len(grants) == 0 {
		return errors.New(usage)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return store.ErrState
	}
	dir, err := service.Prepare(home)
	if err != nil {
		return err
	}
	if args[0] == "preflight" {
		return preflight(ctx, dir, grants)
	}
	registry, err := store.Open(ctx, dir)
	if err != nil {
		return errors.New("cannot open private registry, check ownership and stop any running service")
	}
	defer registry.Close()
	switch args[0] {
	case "register":
		reg, err := registry.Register(ctx, project)
		if err != nil {
			return store.ErrScope
		}
		_, err = fmt.Fprintln(stdout, reg.ID())
		return err
	case "delete":
		if err := registry.Delete(ctx, id); err != nil {
			return errors.New("cannot delete a missing or active grant, revoke it first")
		}
		return nil
	case "revoke":
		if err := registry.Revoke(ctx, id); err != nil {
			return store.ErrScope
		}
		return nil
	}
	regs := make([]*store.Registration, 0, len(grants))
	for _, g := range grants {
		reg, err := registry.Resume(ctx, g.id, g.root)
		if err != nil {
			return store.ErrScope
		}
		regs = append(regs, reg)
	}
	opts.Notice = notices(os.Stderr)
	src, closeSource, err := opts.open(ctx, regs)
	if err != nil {
		return err
	}
	defer closeSource()
	srv := service.New(home, registry, src)
	for _, reg := range regs {
		if err := srv.Register(ctx, reg); err != nil {
			return store.ErrScope
		}
	}
	if !revokeOnHUP {
		return srv.Serve(ctx)
	}
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	select {
	case err := <-done:
		return err
	case <-hup:
		var failure error
		for _, reg := range regs {
			if srv.Revoke(context.Background(), reg.ID()) != nil {
				failure = store.ErrScope
			}
		}
		return errors.Join(failure, <-done)
	}
}
