package cli

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/wavever/CCLimitPing/internal/config"
	"github.com/wavever/CCLimitPing/internal/scheduler"
)

func newWatchCmd() *cobra.Command {
	var dryRun bool
	var live bool
	var bgStartDir string
	text := localizedText()
	cmd := &cobra.Command{
		Use:     "watch [selector]",
		Aliases: []string{"w"},
		Short:   text.watchShort,
		Long:    text.watchLong,
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			// Every startup failure before the commit byte is published back to
			// the parent through ready.json, so it reports the real cause.
			readyPublished := false
			fail := func(err error) error {
				if bgStartDir != "" && !readyPublished {
					_ = publishBgReadyError(bgStartDir, err)
				}
				return err
			}
			if err := ctx.Err(); err != nil {
				return fail(err)
			}

			cfg, err := config.Load()
			if err != nil {
				return fail(err)
			}
			name, err := selectorFrom(cmd, args)
			if err != nil {
				return fail(err)
			}
			targets, err := selectTargets(cfg, name)
			if err != nil {
				return fail(err)
			}
			if err := ctx.Err(); err != nil {
				return fail(err)
			}
			keys := targetAccountKeys(targets)
			release, err := acquireWatchLocks(keys, dryRun)
			if err != nil {
				return fail(err)
			}
			defer release()
			if err := ctx.Err(); err != nil {
				return fail(err)
			}

			if bgStartDir != "" {
				if err := publishBgReady(bgStartDir, bgReady{
					PID:      os.Getpid(),
					Accounts: accountStoresForTargets(targets),
				}); err != nil {
					return fail(err)
				}
				readyPublished = true
				if err := awaitBgCommit(ctx, cmd.InOrStdin()); err != nil {
					return err
				}
			}

			s := scheduler.New(cfg, targets, dryRun, live, cmd.OutOrStdout())
			s.Run(ctx)
			return nil
		},
	}
	cmd.Flags().String(providerFlagName, "", text.providerFlag)
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, text.watchDryRunFlag)
	cmd.Flags().BoolVar(&live, "live", false, text.watchLiveFlag)
	cmd.Flags().StringVar(&bgStartDir, bgStartDirFlagName, "", "internal: background start transaction directory")
	_ = cmd.Flags().MarkHidden(bgStartDirFlagName)
	return cmd
}

func targetAccountKeys(targets []scheduler.Target) []config.AccountKey {
	keys := make([]config.AccountKey, 0, len(targets))
	for _, t := range targets {
		keys = append(keys, t.Provider.Account().Key)
	}
	return keys
}
