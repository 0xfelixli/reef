package cli

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/0xfelixli/reef/internal/config"
)

func newProviderAliasCmd(resolveCfgPath func() string, jsonOut *bool) *cobra.Command {
	var remove bool
	cmd := &cobra.Command{
		Use:   "alias <provider> [upstream] [alias]",
		Short: "List, set, or remove model name aliases for a provider",
		Long: "Model aliases expose a short, stable name for an upstream model:\n" +
			"  reef provider alias relay Axxx Axx   # /v1/models shows Axx, requests can use Axx or relay/Axx\n" +
			"  reef provider alias relay           # list aliases\n" +
			"  reef provider alias relay Axxx --rm # remove an alias",
		Args: cobra.RangeArgs(1, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			p := resolveCfgPath()
			cfg, err := config.Load(p)
			if err != nil {
				return err
			}
			providerID := strings.TrimSpace(args[0])
			switch len(args) {
			case 1:
				aliases, err := listProviderAliases(cfg, providerID)
				if err != nil {
					return err
				}
				if *jsonOut {
					return printJSON(aliases)
				}
				if len(aliases) == 0 {
					fmt.Printf("Provider %q has no model aliases.\n", providerID)
					return nil
				}
				keys := make([]string, 0, len(aliases))
				for upstream := range aliases {
					keys = append(keys, upstream)
				}
				sort.Strings(keys)
				for _, upstream := range keys {
					fmt.Printf("%-16s %s → %s\n", providerID, upstream, aliases[upstream])
				}
				return nil
			case 2:
				if !remove {
					return fmt.Errorf("alias name is required (or pass --rm to remove)")
				}
				if err := removeProviderAlias(cfg, providerID, args[1]); err != nil {
					return err
				}
				if err := persistProviderAlias(p, cfg, providerID, args[1], "", true); err != nil {
					return err
				}
				fmt.Printf("✓ %s: removed alias for %s\n", providerID, args[1])
				return nil
			default:
				if remove {
					return fmt.Errorf("--rm takes only <provider> <upstream>")
				}
				alias := strings.TrimSpace(args[2])
				if err := setProviderAlias(cfg, providerID, args[1], alias); err != nil {
					return err
				}
				if err := persistProviderAlias(p, cfg, providerID, args[1], alias, false); err != nil {
					return err
				}
				fmt.Printf("✓ %s: %s → %s\n", providerID, args[1], alias)
				return nil
			}
		},
	}
	cmd.Flags().BoolVar(&remove, "rm", false, "remove the alias for <upstream>")
	return cmd
}

func findProvider(cfg *config.Config, providerID string) (*config.ProviderConfig, error) {
	return cfg.FindProvider(providerID)
}

func listProviderAliases(cfg *config.Config, providerID string) (map[string]string, error) {
	p, err := cfg.FindProvider(providerID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(p.ModelAliases))
	for upstream, alias := range p.ModelAliases {
		out[upstream] = alias
	}
	return out, nil
}

func setProviderAlias(cfg *config.Config, providerID, upstream, alias string) error {
	return cfg.SetProviderModelAlias(providerID, upstream, alias)
}

func removeProviderAlias(cfg *config.Config, providerID, upstream string) error {
	return cfg.RemoveProviderModelAlias(providerID, upstream)
}

// persistProviderAlias applies the change through the running daemon so it takes
// effect immediately. A stopped daemon picks the saved file up via the config
// watcher; the dedicated admin endpoint is used because a full provider upsert
// cannot express "remove the last alias" (an empty map is omitted from JSON).
func persistProviderAlias(cfgPath string, cfg *config.Config, providerID, upstream, alias string, remove bool) error {
	client := adminClientFor(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := client.SetProviderAlias(ctx, providerID, upstream, alias, remove); err == nil {
		return nil
	}
	return config.Save(cfgPath, cfg)
}
