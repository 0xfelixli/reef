package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/0xfelixli/reef/internal/agents"
	"github.com/0xfelixli/reef/internal/autostart"
	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/router"
	"github.com/0xfelixli/reef/internal/tui"
	"github.com/0xfelixli/reef/internal/version"
)

func NewRootCmd() *cobra.Command {
	var cfgPath string
	var jsonOut bool

	root := &cobra.Command{
		Use:          "reef",
		Short:        "Local AI gateway, failover router & TUI for coding agents",
		SilenceUsage: true,
	}
	root.PersistentFlags().StringVar(&cfgPath, "config", "", "path to config.yaml (default ~/.config/reef/config.yaml)")
	root.PersistentFlags().BoolVar(&jsonOut, "json", false, "output structured JSON")

	resolveCfgPath := func() string {
		if cfgPath != "" {
			return cfgPath
		}
		return config.ConfigPath()
	}

	// init
	root.AddCommand(&cobra.Command{
		Use:   "init",
		Short: "Initialize ~/.config/reef/config.yaml",
		RunE: func(cmd *cobra.Command, args []string) error {
			p := resolveCfgPath()
			if _, err := os.Stat(p); err == nil {
				fmt.Printf("Config already exists at %s\n", p)
				return nil
			}
			if _, err := config.EnsureAccessTokens(config.DefaultConfig(), p); err != nil {
				return err
			}
			fmt.Printf("✓ Initialized %s\n", p)
			fmt.Println("Next steps:")
			fmt.Println("  1. Set ANTHROPIC_API_KEY / OPENAI_API_KEY or edit config.yaml")
			fmt.Println("  2. reef up")
			fmt.Println("  3. reef tui")
			fmt.Println("  4. eval \"$(reef env claude)\"")
			return nil
		},
	})

	// serve (foreground)
	root.AddCommand(&cobra.Command{
		Use:   "serve",
		Short: "Run gateway and admin server in foreground",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runServe(resolveCfgPath())
		},
	})

	// up
	var fg bool
	upCmd := &cobra.Command{
		Use:   "up",
		Short: "Start the reef gateway daemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			p := resolveCfgPath()
			if _, err := os.Stat(p); os.IsNotExist(err) {
				_ = config.Save(p, config.DefaultConfig())
			}
			if fg {
				return runServe(p)
			}
			if err := startDaemonDetached(p); err != nil {
				return err
			}
			cfg, _ := config.Load(p)
			fmt.Printf("✓ reef daemon running on http://%s\n", cfg.Server.Listen)
			fmt.Printf("  WebUI: http://%s\n", cfg.Server.AdminListen)
			return nil
		},
	}
	upCmd.Flags().BoolVar(&fg, "fg", false, "run in foreground")
	root.AddCommand(upCmd)

	// down
	root.AddCommand(&cobra.Command{
		Use:   "down",
		Short: "Stop the reef gateway daemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := stopDaemon(resolveCfgPath()); err != nil {
				return err
			}
			fmt.Println("✓ reef daemon stopped")
			if autostart.IsEnabled() {
				fmt.Println("  Note: macOS Login Start (KeepAlive) is enabled; launchd may restart reef automatically. Run `reef autostart off` to disable it.")
			}
			return nil
		},
	})

	// restart
	root.AddCommand(&cobra.Command{
		Use:   "restart",
		Short: "Restart the reef gateway daemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			p := resolveCfgPath()
			_ = stopDaemon(p)
			if err := startDaemonDetached(p); err != nil {
				return err
			}
			cfg, _ := config.Load(p)
			fmt.Printf("✓ reef daemon restarted on http://%s (WebUI: http://%s)\n", cfg.Server.Listen, cfg.Server.AdminListen)
			return nil
		},
	})

	// tui
	root.AddCommand(&cobra.Command{
		Use:   "tui",
		Short: "Launch the 5-tab interactive terminal dashboard",
		RunE: func(cmd *cobra.Command, args []string) error {
			p := resolveCfgPath()
			cfg, err := config.Load(p)
			if err != nil {
				return err
			}
			if _, err := config.EnsureAccessTokens(cfg, p); err != nil {
				return err
			}
			return tui.Run(cfg.Server.AdminListen, p, func() error {
				if _, err := os.Stat(p); os.IsNotExist(err) {
					_ = config.Save(p, config.DefaultConfig())
				}
				return startDaemonDetached(p)
			}, config.ResolveSecret(cfg.Server.AdminToken))
		},
	})

	// web (WebUI)
	root.AddCommand(&cobra.Command{
		Use:     "web",
		Aliases: []string{"wui", "ui"},
		Short:   "Open the embedded WebUI in your browser (starts daemon if offline)",
		RunE: func(cmd *cobra.Command, args []string) error {
			p := resolveCfgPath()
			if _, err := os.Stat(p); os.IsNotExist(err) {
				_ = config.Save(p, config.DefaultConfig())
			}
			cfg, err := config.Load(p)
			if err != nil {
				return err
			}
			if err := startDaemonDetached(p); err != nil {
				return err
			}
			url := "http://" + cfg.Server.AdminListen
			fmt.Printf("🪸 Opening reef WebUI: %s\n", url)
			switch runtime.GOOS {
			case "darwin":
				return exec.Command("open", url).Start()
			case "linux":
				return exec.Command("xdg-open", url).Start()
			default:
				return nil
			}
		},
	})

	// status
	root.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Show gateway status and today's usage summary",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(resolveCfgPath())
			if err != nil {
				return err
			}
			client := adminClientFor(cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			st, err := client.Status(ctx)
			if err != nil {
				if jsonOut {
					return printJSON(map[string]any{"running": false, "error": err.Error()})
				}
				fmt.Println("reef daemon: OFFLINE")
				return nil
			}
			provs, _ := client.Providers(ctx)
			stats, _ := client.Stats(ctx, "today")
			if jsonOut {
				return printJSON(map[string]any{"status": st, "providers": provs, "today": stats})
			}
			fmt.Printf("reef %s  ● LIVE  http://%s  (mode: %s, uptime: %ds)\n",
				st.Version, st.Listen, st.RouteMode, st.UptimeSec)
			if stats != nil {
				fmt.Printf("Today: %d requests (%d err) | %d in / %d out tokens | $%.4f\n",
					stats.Requests, stats.Errors, stats.InputTokens, stats.OutputTokens, stats.TotalCostUSD)
			}
			healthy := 0
			for _, p := range provs {
				if p.State == "healthy" {
					healthy++
				}
			}
			fmt.Printf("Providers: %d/%d healthy\n", healthy, len(provs))
			return nil
		},
	})

	// env
	root.AddCommand(&cobra.Command{
		Use:   "env <claude|codex|pi|omp|fx|opencode|gemini>",
		Short: "Print shell exports to point an agent at reef",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(resolveCfgPath())
			if err != nil {
				return err
			}
			base := "http://" + cfg.Server.Listen
			tok := config.ResolveSecret(cfg.Server.AuthToken)
			agent := strings.ToLower(args[0])
			if tok == "" {
				tok = fmt.Sprintf("rk-%s-local", agent)
			}
			switch agent {
			case "claude", "claude-code":
				fmt.Printf("export ANTHROPIC_BASE_URL=%q\n", base)
				fmt.Printf("export ANTHROPIC_AUTH_TOKEN=%q\n", tok)
			case "codex", "openai", "pi", "omp":
				fmt.Printf("export OPENAI_BASE_URL=%q\n", base+"/v1")
				fmt.Printf("export OPENAI_API_KEY=%q\n", tok)
			case "opencode":
				fmt.Printf("export OPENAI_BASE_URL=%q\n", base+"/v1")
				fmt.Printf("export OPENAI_API_KEY=%q\n", tok)
				fmt.Printf("export ANTHROPIC_BASE_URL=%q\n", base)
				fmt.Printf("export ANTHROPIC_API_KEY=%q\n", tok)
			case "gemini":
				fmt.Printf("export GEMINI_API_BASE_URL=%q\n", base)
				fmt.Printf("export GEMINI_API_KEY=%q\n", tok)
			case "fx":
				fmt.Printf("export REEF_AUTH_TOKEN=%q\n", tok)
				fmt.Printf("# Run `reef sync fx` to configure ~/.fx/settings.json\n")
			default:
				return fmt.Errorf("unknown agent %q (supported: claude, codex, pi, omp, fx, opencode, gemini)", agent)
			}
			return nil
		},
	})

	// models
	root.AddCommand(&cobra.Command{
		Use:   "models",
		Short: "List all active models, aliases, and routes available through reef",
		RunE: func(cmd *cobra.Command, args []string) error {
			p := resolveCfgPath()
			cfg, err := config.Load(p)
			if err != nil {
				return err
			}
			rt := router.New(cfg, nil)
			active := rt.ListActiveModels()
			if jsonOut {
				return printJSON(active)
			}
			if len(active) == 0 {
				fmt.Println("No active models. Add a provider with `reef provider add` or check `reef doctor`.")
				return nil
			}
			fmt.Printf("%-32s %-8s %-18s %s\n", "MODEL ID", "KIND", "PROVIDERS", "UPSTREAM")
			for _, m := range active {
				kind := "model"
				if m.IsRoute {
					kind = "route"
				} else if m.IsAlias {
					kind = "alias"
				}
				provs := strings.Join(m.Providers, ",")
				if provs == "" {
					provs = m.ProviderID
				}
				up := m.UpstreamModel
				if up == "" {
					up = "—"
				}
				fmt.Printf("%-32s %-8s %-18s %s\n", m.ID, kind, provs, up)
			}
			return nil
		},
	})

	// sync
	var syncModel string
	var syncRestore bool
	var syncClean bool
	syncCmd := &cobra.Command{
		Use:   "sync [codex|pi|omp|claude|fx|opencode|gemini|all|status]",
		Short: "Inspect or write reef gateway & models into agent config files (with automatic backup)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p := resolveCfgPath()
			cfg, err := config.Load(p)
			if err != nil {
				return err
			}
			rt := router.New(cfg, nil)
			models := rt.ListModels()
			activeSet := make(map[string]bool, len(models))
			for _, m := range models {
				activeSet[m] = true
			}

			// No arg or "status": list all agent sync statuses
			if len(args) == 0 || strings.EqualFold(args[0], "status") {
				statuses := agents.ListStatus(cfg)
				type agentView struct {
					agents.Status
					Stale bool `json:"stale"`
				}
				views := make([]agentView, 0, len(statuses))
				for _, st := range statuses {
					stale := st.Connected && st.CurrentModel != "" && len(models) > 0 && !activeSet[st.CurrentModel]
					views = append(views, agentView{Status: st, Stale: stale})
				}
				if jsonOut {
					return printJSON(views)
				}
				fmt.Printf("%-12s %-12s %-34s %s\n", "AGENT", "STATUS", "CURRENT MODEL", "CONFIG")
				for _, v := range views {
					state := "not synced"
					if v.Stale {
						state = "⚠ stale"
					} else if v.Connected {
						state = "● synced"
					} else if v.Drifted {
						state = "◐ drifted"
					} else if !v.Installed {
						state = "uninstalled"
					}
					cur := v.CurrentModel
					if cur == "" {
						cur = "—"
					}
					fmt.Printf("%-12s %-12s %-34s %s\n", v.ID, state, cur, v.ConfigPath)
				}
				return nil
			}

			target := strings.ToLower(strings.TrimSpace(args[0]))
			if syncRestore {
				if target == "all" {
					var restored []string
					for _, st := range agents.ListStatus(cfg) {
						if st.HasBackup {
							if err := agents.Restore(st.ID); err != nil {
								return err
							}
							restored = append(restored, st.ID)
						}
					}
					if jsonOut {
						return printJSON(map[string]any{"restored": restored})
					}
					fmt.Printf("✓ Restored %d agent configs (%s)\n", len(restored), strings.Join(restored, ", "))
					return nil
				}
				if err := agents.Restore(target); err != nil {
					return err
				}
				if jsonOut {
					return printJSON(map[string]any{"restored": []string{target}})
				}
				fmt.Printf("✓ Restored %s config from backup\n", target)
				return nil
			}

			if _, err := config.EnsureAccessTokens(cfg, p); err != nil {
				return err
			}

			if target == "all" {
				var synced []string
				for _, st := range agents.ListStatus(cfg) {
					if !st.Connected {
						continue
					}
					def := syncModel
					if def == "" && activeSet[st.CurrentModel] {
						def = st.CurrentModel
					}
					var sel []string
					for _, sm := range st.SyncedModels {
						if activeSet[sm] {
							sel = append(sel, sm)
						}
					}
					clean := st.CleanMode || syncClean
					if err := agents.SyncWithOptions(st.ID, agents.SyncOptions{
						Model:     def,
						FastModel: st.FastModel,
						Models:    sel,
						Clean:     clean,
					}, cfg, models); err != nil {
						return fmt.Errorf("sync %s: %w", st.ID, err)
					}
					synced = append(synced, st.ID)
				}
				if jsonOut {
					return printJSON(map[string]any{
						"synced":  synced,
						"gateway": "http://" + cfg.Server.Listen,
						"models":  models,
					})
				}
				if len(synced) == 0 {
					fmt.Println("No connected agents to sync. Run `reef sync <agent>` first.")
					return nil
				}
				fmt.Printf("✓ Synced %d connected agents (%s) to http://%s (%d models)\n", len(synced), strings.Join(synced, ", "), cfg.Server.Listen, len(models))
				return nil
			}

			if err := agents.SyncWithOptions(target, agents.SyncOptions{
				Model: syncModel,
				Clean: syncClean,
			}, cfg, models); err != nil {
				return err
			}
			if jsonOut {
				return printJSON(map[string]any{
					"agent":   target,
					"gateway": "http://" + cfg.Server.Listen,
					"model":   syncModel,
					"models":  models,
					"clean":   syncClean,
				})
			}
			fmt.Printf("✓ Synced %s to http://%s (%d models)\n", target, cfg.Server.Listen, len(models))
			return nil
		},
	}
	syncCmd.Flags().StringVar(&syncModel, "model", "", "default model to set for this agent")
	syncCmd.Flags().BoolVar(&syncRestore, "restore", false, "restore agent config from .bak-reef backup")
	syncCmd.Flags().BoolVar(&syncClean, "clean", false, "keep only reef provider (multi-provider agents)")
	root.AddCommand(syncCmd)

	// provider subcommands
	provCmd := &cobra.Command{Use: "provider", Short: "Manage upstream providers"}
	provCmd.AddCommand(&cobra.Command{
		Use:   "ls",
		Short: "List providers and health",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(resolveCfgPath())
			if err != nil {
				return err
			}
			client := adminClientFor(cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			provs, err := client.Providers(ctx)
			if err != nil {
				return err
			}
			if jsonOut {
				return printJSON(provs)
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "PRI\tID\tTYPE\tSTATE\tTTFT\tKEY")
			for _, p := range provs {
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%dms\t%s\n", p.Priority, p.ID, p.Type, p.State, p.LastTTFTMs, p.APIKeyMasked)
			}
			return tw.Flush()
		},
	})
	provCmd.AddCommand(&cobra.Command{
		Use:   "test [id]",
		Short: "Probe provider latency & health (omit id to probe all)",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(resolveCfgPath())
			if err != nil {
				return err
			}
			id := "*"
			if len(args) > 0 {
				id = args[0]
			}
			client := adminClientFor(cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			res, err := client.ProbeProvider(ctx, id)
			if err != nil {
				return err
			}
			if jsonOut {
				return printJSON(res)
			}
			for _, r := range res {
				if r.Error != "" {
					fmt.Printf("✗ %-18s %4dms  %s\n", r.ID, r.TTFTMs, r.Error)
				} else {
					fmt.Printf("✓ %-18s %4dms  HTTP %d\n", r.ID, r.TTFTMs, r.StatusCode)
				}
			}
			return nil
		},
	})
	provCmd.AddCommand(&cobra.Command{
		Use:   "smoke <id> [model]",
		Short: "Send a minimal real completion request to verify key & model end-to-end",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(resolveCfgPath())
			if err != nil {
				return err
			}
			model := ""
			if len(args) > 1 {
				model = args[1]
			}
			client := adminClientFor(cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			res, err := client.SmokeTestProvider(ctx, args[0], model)
			if err != nil {
				return err
			}
			if jsonOut {
				return printJSON(res)
			}
			if !res.OK {
				fmt.Printf("✗ %s (%s)  %dms  %s\n", args[0], res.Model, res.TTFTMs, res.Error)
				return nil
			}
			fmt.Printf("✓ %s (%s)  %dms  reply=%q\n", args[0], res.Model, res.TTFTMs, res.Reply)
			return nil
		},
	})
	var addType, addURL, addKey, addKeys, addModels, addName, addProxy string
	var addPriority, addTimeout int
	var addMultiplier float64
	addProvCmd := &cobra.Command{
		Use:   "add <id>",
		Short: "Add or update an upstream provider (hot-reloads if daemon is running)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p := resolveCfgPath()
			cfg, err := config.Load(p)
			if err != nil {
				return err
			}
			var models []string
			for _, m := range strings.Split(addModels, ",") {
				if s := strings.TrimSpace(m); s != "" {
					models = append(models, s)
				}
			}
			var extraKeys []string
			for _, k := range strings.Split(addKeys, ",") {
				if s := strings.TrimSpace(k); s != "" {
					extraKeys = append(extraKeys, s)
				}
			}
			pc := config.ProviderConfig{
				ID:              args[0],
				Name:            addName,
				Type:            addType,
				BaseURL:         addURL,
				APIKey:          addKey,
				APIKeys:         extraKeys,
				Priority:        addPriority,
				PriceMultiplier: addMultiplier,
				Proxy:           addProxy,
				TimeoutSec:      addTimeout,
				Enabled:         true,
				Models:          models,
			}
			// Try live daemon first so it hot-reloads
			client := adminClientFor(cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if _, err := client.UpsertProvider(ctx, pc); err == nil {
				fmt.Printf("✓ Saved provider %q (live reloaded)\n", pc.ID)
				return nil
			}
			// Fallback: save directly to config.yaml
			updated := false
			for i := range cfg.Providers {
				if cfg.Providers[i].ID == pc.ID {
					if pc.APIKey == "" {
						pc.APIKey = cfg.Providers[i].APIKey
					}
					if pc.ModelAliases == nil {
						pc.ModelAliases = cfg.Providers[i].ModelAliases
					}
					if pc.Headers == nil {
						pc.Headers = cfg.Providers[i].Headers
					}
					cfg.Providers[i] = pc
					updated = true
					break
				}
			}
			if !updated {
				cfg.Providers = append(cfg.Providers, pc)
			}
			if err := config.Save(p, cfg); err != nil {
				return err
			}
			fmt.Printf("✓ Saved provider %q to %s\n", pc.ID, p)
			return nil
		},
	}
	addProvCmd.Flags().StringVar(&addType, "type", "openai-compat", "provider type: anthropic|openai|openai-compat|gemini|ollama")
	addProvCmd.Flags().StringVar(&addURL, "url", "", "base URL (optional, uses default for known types)")
	addProvCmd.Flags().StringVar(&addKey, "key", "", "API key or ${ENV_VAR}")
	addProvCmd.Flags().StringVar(&addKeys, "keys", "", "comma-separated backup API keys for auto-rotation")
	addProvCmd.Flags().StringVar(&addModels, "models", "", "comma-separated model names")
	addProvCmd.Flags().StringVar(&addName, "name", "", "display name")
	addProvCmd.Flags().IntVar(&addPriority, "priority", 0, "provider priority (1 = highest)")
	addProvCmd.Flags().Float64Var(&addMultiplier, "multiplier", 0, "cost multiplier for relay pricing (e.g. 0.5)")
	addProvCmd.Flags().StringVar(&addProxy, "proxy", "", "per-provider HTTP proxy override")
	addProvCmd.Flags().IntVar(&addTimeout, "timeout", 0, "per-provider header timeout in seconds")
	provCmd.AddCommand(addProvCmd)
	provCmd.AddCommand(newProviderAliasCmd(resolveCfgPath, &jsonOut))

	provCmd.AddCommand(&cobra.Command{
		Use:   "rm <id>",
		Short: "Remove an upstream provider",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p := resolveCfgPath()
			cfg, err := config.Load(p)
			if err != nil {
				return err
			}
			client := adminClientFor(cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if _, err := client.DeleteProvider(ctx, args[0]); err == nil {
				fmt.Printf("✓ Deleted provider %q (live reloaded)\n", args[0])
				return nil
			}
			next := make([]config.ProviderConfig, 0, len(cfg.Providers))
			found := false
			for _, pr := range cfg.Providers {
				if pr.ID == args[0] {
					found = true
					continue
				}
				next = append(next, pr)
			}
			if !found {
				return fmt.Errorf("provider %q not found", args[0])
			}
			cfg.Providers = next
			if err := config.Save(p, cfg); err != nil {
				return err
			}
			fmt.Printf("✓ Deleted provider %q\n", args[0])
			return nil
		},
	})
	root.AddCommand(provCmd)

	// route subcommands
	routeCmd := &cobra.Command{Use: "route", Short: "Inspect and switch model routes"}
	routeCmd.AddCommand(&cobra.Command{
		Use:   "ls",
		Short: "List configured routes",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(resolveCfgPath())
			if err != nil {
				return err
			}
			client := adminClientFor(cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			routes, err := client.Routes(ctx)
			if err != nil {
				return err
			}
			if jsonOut {
				return printJSON(routes)
			}
			for _, rt := range routes {
				var chain []string
				for i, t := range rt.Targets {
					mark := ""
					if i == rt.ActiveTarget {
						mark = "★"
					}
					chain = append(chain, fmt.Sprintf("%s%s/%s", mark, t.Provider, t.Model))
				}
				fmt.Printf("%-22s [%s]  %s\n", rt.Name, rt.Strategy, strings.Join(chain, " → "))
			}
			return nil
		},
	})
	var routeStrategy string
	routeSetCmd := &cobra.Command{
		Use:   "set <name> <provider[/model]> [provider[/model]...]",
		Short: "Create or update a route chain (hot-reloads if daemon is running)",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			p := resolveCfgPath()
			cfg, err := config.Load(p)
			if err != nil {
				return err
			}
			name := strings.TrimSpace(args[0])
			var targets []config.RouteTarget
			for _, raw := range args[1:] {
				prov, model, _ := strings.Cut(strings.TrimSpace(raw), "/")
				if prov == "" {
					continue
				}
				targets = append(targets, config.RouteTarget{Provider: prov, Model: model})
			}
			if len(targets) == 0 {
				return fmt.Errorf("at least one valid provider target is required")
			}
			client := adminClientFor(cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if _, err := client.UpsertRoute(ctx, name, routeStrategy, targets); err == nil {
				fmt.Printf("✓ Saved route %q [%s] (%d targets, live reloaded)\n", name, routeStrategy, len(targets))
				return nil
			}
			if cfg.Routes == nil {
				cfg.Routes = map[string]config.RouteConfig{}
			}
			cfg.Routes[name] = config.RouteConfig{Strategy: routeStrategy, Targets: targets}
			if err := config.Save(p, cfg); err != nil {
				return err
			}
			fmt.Printf("✓ Saved route %q to %s\n", name, p)
			return nil
		},
	}
	routeSetCmd.Flags().StringVar(&routeStrategy, "strategy", "failover", "routing strategy: failover|round-robin|manual")
	routeCmd.AddCommand(routeSetCmd)

	routeCmd.AddCommand(&cobra.Command{
		Use:   "switch <name> <index>",
		Short: "Pin active primary target index (0-based) for a route",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(resolveCfgPath())
			if err != nil {
				return err
			}
			idx, err := strconv.Atoi(args[1])
			if err != nil || idx < 0 {
				return fmt.Errorf("index must be a non-negative integer")
			}
			client := adminClientFor(cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			if _, err := client.SetRouteActive(ctx, args[0], idx); err != nil {
				return err
			}
			fmt.Printf("✓ Route %q active target → #%d\n", args[0], idx)
			return nil
		},
	})

	routeCmd.AddCommand(&cobra.Command{
		Use:   "rm <name>",
		Short: "Remove a configured route",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p := resolveCfgPath()
			cfg, err := config.Load(p)
			if err != nil {
				return err
			}
			client := adminClientFor(cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if _, err := client.DeleteRoute(ctx, args[0]); err == nil {
				fmt.Printf("✓ Deleted route %q (live reloaded)\n", args[0])
				return nil
			}
			if _, ok := cfg.Routes[args[0]]; !ok {
				return fmt.Errorf("route %q not found", args[0])
			}
			delete(cfg.Routes, args[0])
			if err := config.Save(p, cfg); err != nil {
				return err
			}
			fmt.Printf("✓ Deleted route %q\n", args[0])
			return nil
		},
	})
	root.AddCommand(routeCmd)

	// doctor
	root.AddCommand(&cobra.Command{
		Use:   "doctor",
		Short: "Diagnose reef config, daemon, proxy, providers, and agent sync state",
		RunE: func(cmd *cobra.Command, args []string) error {
			p := resolveCfgPath()
			_, statErr := os.Stat(p)
			cfgExists := statErr == nil
			cfg, err := config.Load(p)
			if err != nil {
				return err
			}
			var fixes []string
			if !cfgExists {
				fixes = append(fixes, "reef init")
			}

			client := adminClientFor(cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			daemonLive := false
			var daemonListen, webuiListen string
			var uptimeSec int64
			if st, err := client.Status(ctx); err == nil {
				daemonLive = true
				daemonListen = "http://" + st.Listen
				webuiListen = "http://" + st.AdminListen
				uptimeSec = st.UptimeSec
			} else {
				fixes = append(fixes, "reef up")
			}

			proxyStatus := "direct"
			if cfg.Server.Proxy != "" {
				proxyStatus = "unreachable"
				if u, err := url.Parse(cfg.Server.Proxy); err == nil && u.Host != "" {
					if conn, err := net.DialTimeout("tcp", u.Host, 1500*time.Millisecond); err == nil {
						_ = conn.Close()
						proxyStatus = "reachable"
					}
				}
				if proxyStatus == "unreachable" {
					fixes = append(fixes, "check upstream proxy "+cfg.Server.Proxy)
				}
			}

			enabled, ready := 0, 0
			for _, pr := range cfg.Providers {
				if pr.Enabled {
					enabled++
					if pr.Type == "ollama" || len(pr.EffectiveAPIKeys()) > 0 {
						ready++
					}
				}
			}
			if ready == 0 {
				fixes = append(fixes, "reef provider add <id>")
			}

			rt := router.New(cfg, nil)
			activeModels := rt.ListModels()
			activeSet := make(map[string]bool, len(activeModels))
			for _, m := range activeModels {
				activeSet[m] = true
			}

			agentStatuses := agents.ListStatus(cfg)
			synced := 0
			var staleAgents []string
			for _, a := range agentStatuses {
				if a.Connected {
					synced++
					if a.CurrentModel != "" && len(activeModels) > 0 && !activeSet[a.CurrentModel] {
						staleAgents = append(staleAgents, a.ID)
					}
				}
			}
			if len(staleAgents) > 0 {
				fixes = append(fixes, "reef sync all")
			}

			if jsonOut {
				return printJSON(map[string]any{
					"ok":            len(fixes) == 0,
					"config":        map[string]any{"path": p, "exists": cfgExists},
					"daemon":        map[string]any{"live": daemonLive, "gateway": daemonListen, "webui": webuiListen, "uptime_sec": uptimeSec},
					"proxy":         map[string]any{"url": cfg.Server.Proxy, "status": proxyStatus},
					"providers":     map[string]any{"total": len(cfg.Providers), "enabled": enabled, "ready": ready},
					"routes":        len(cfg.Routes),
					"active_models": activeModels,
					"agents":        map[string]any{"synced": synced, "stale": staleAgents},
					"autostart":     autostart.IsEnabled(),
					"fixes":         fixes,
				})
			}

			fmt.Printf("Config   : %s", p)
			if cfgExists {
				fmt.Println("  (ok)")
			} else {
				fmt.Println("  (not initialized — run `reef init`)")
			}
			if daemonLive {
				fmt.Printf("Daemon   : ● LIVE  gateway=%s  webui=%s  uptime=%ds\n", daemonListen, webuiListen, uptimeSec)
			} else {
				fmt.Printf("Daemon   : ○ OFFLINE  (run `reef up`)\n")
			}
			if cfg.Server.Proxy != "" {
				fmt.Printf("Proxy    : %s (%s)\n", cfg.Server.Proxy, proxyStatus)
			} else {
				fmt.Println("Proxy    : direct")
			}
			fmt.Printf("Providers: %d total, %d enabled, %d with credentials\n", len(cfg.Providers), enabled, ready)
			fmt.Printf("Models   : %d active, %d explicit routes\n", len(activeModels), len(cfg.Routes))
			if len(staleAgents) > 0 {
				fmt.Printf("Agents   : %d synced (⚠ stale: %s — run `reef sync all`)\n", synced, strings.Join(staleAgents, ", "))
			} else {
				fmt.Printf("Agents   : %d synced\n", synced)
			}
			fmt.Printf("Autostart: %v\n", autostart.IsEnabled())
			if len(fixes) > 0 {
				fmt.Printf("Fixes    : %s\n", strings.Join(fixes, " ; "))
			}
			return nil
		},
	})

	// logs
	var logLines int
	var logFollow bool
	logsCmd := &cobra.Command{
		Use:   "logs",
		Short: "Show daemon log output (~/.config/reef/reef.log)",
		RunE: func(cmd *cobra.Command, args []string) error {
			lp := config.LogPath()
			if _, err := os.Stat(lp); os.IsNotExist(err) {
				fmt.Printf("No log file yet at %s\n", lp)
				return nil
			}
			tailArgs := []string{"-n", strconv.Itoa(logLines)}
			if logFollow {
				tailArgs = append(tailArgs, "-f")
			}
			tailArgs = append(tailArgs, lp)
			c := exec.Command("tail", tailArgs...)
			c.Stdout = os.Stdout
			c.Stderr = os.Stderr
			return c.Run()
		},
	}
	logsCmd.Flags().IntVarP(&logLines, "lines", "n", 50, "number of lines to show")
	logsCmd.Flags().BoolVarP(&logFollow, "follow", "f", false, "follow log output")
	root.AddCommand(logsCmd)

	// stats
	var window string
	statsCmd := &cobra.Command{
		Use:   "stats",
		Short: "Show token usage and cost breakdown",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(resolveCfgPath())
			if err != nil {
				return err
			}
			client := adminClientFor(cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			sum, err := client.Stats(ctx, window)
			if err != nil {
				return err
			}
			if jsonOut {
				return printJSON(sum)
			}
			fmt.Printf("Window: %s | Requests: %d (errors: %d) | Cost: $%.4f | Avg TTFT: %.0fms\n",
				window, sum.Requests, sum.Errors, sum.TotalCostUSD, sum.AvgTTFTMs)
			if len(sum.ByAgent) > 0 {
				fmt.Println("\nBy Agent:")
				for _, g := range sum.ByAgent {
					fmt.Printf("  %-14s %4d req  %d in / %d out  $%.4f\n", g.Key, g.Requests, g.InputTokens, g.OutputTokens, g.CostUSD)
				}
			}
			if len(sum.ByProvider) > 0 {
				fmt.Println("\nBy Provider:")
				for _, g := range sum.ByProvider {
					fmt.Printf("  %-14s %4d req  %d err  $%.4f\n", g.Key, g.Requests, g.Errors, g.CostUSD)
				}
			}
			return nil
		},
	}
	statsCmd.Flags().StringVar(&window, "window", "today", "stats window: today, 24h, 7d, 30d")
	root.AddCommand(statsCmd)

	// traffic
	root.AddCommand(newTrafficCmd(resolveCfgPath, &jsonOut))

	// autostart
	root.AddCommand(&cobra.Command{
		Use:   "autostart [on|off|status]",
		Short: "Manage macOS LaunchAgent autostart",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			action := "status"
			if len(args) == 1 {
				action = args[0]
			}
			switch action {
			case "on":
				if err := autostart.Enable(""); err != nil {
					return err
				}
				fmt.Println("✓ macOS Login Start enabled")
			case "off":
				if err := autostart.Disable(); err != nil {
					return err
				}
				fmt.Println("✓ macOS Login Start disabled")
			default:
				fmt.Printf("macOS Login Start: %v\n", autostart.IsEnabled())
			}
			return nil
		},
	})

	// version
	root.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print reef version",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Printf("reef %s (%s)\n", version.Version, version.Commit)
		},
	})

	return root
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
