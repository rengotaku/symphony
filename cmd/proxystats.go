package cmd

import (
	"encoding/json"
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"symphony/internal/proxy"
)

// proxyStatsCmd renders the FQDN frequency table extracted from a tinyproxy
// access log. The bot path (#79) runs with AllowAll=true and operators use
// this command to mine the per-run logs for an eventual allow-list.
//
// The output deliberately omits Path / Query — only the FQDN, hit count,
// and last-seen timestamp are surfaced, so URL-embedded tokens never reach
// stdout.
func proxyStatsCmd() *cobra.Command {
	var (
		top    int
		format string
	)

	c := &cobra.Command{
		Use:   "proxy-stats <log-path>",
		Short: "Summarize FQDNs from a tinyproxy access log",
		Long: `Read a tinyproxy access log written by symphony's bot or coding sandbox
and print the top FQDNs by hit count. Use this to convert AllowAll=true
log shards (bot path, #79) into a tighter allow-list.

Only the host portion of each request is surfaced — URL paths and query
strings are never printed, so tokens accidentally embedded in URLs never
leak to stdout.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if top <= 0 {
				return fmt.Errorf("--top must be a positive integer")
			}
			if format != "text" && format != "json" {
				return fmt.Errorf("--format must be text or json")
			}

			domains, err := proxy.ParseAllowedDomains(args[0])
			if err != nil {
				return fmt.Errorf("parse allowed domains: %w", err)
			}
			if len(domains) > top {
				domains = domains[:top]
			}

			w := cmd.OutOrStdout()

			if format == "json" {
				enc := json.NewEncoder(w)
				enc.SetIndent("", "  ")
				return enc.Encode(domains)
			}

			if len(domains) == 0 {
				_, err := fmt.Fprintln(w, "(no FQDNs found in log)")
				return err
			}

			tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
			defer func() { _ = tw.Flush() }()
			if _, err := fmt.Fprintln(tw, "Domain\tCount\tLast Seen"); err != nil {
				return err
			}
			if _, err := fmt.Fprintln(tw, "------\t-----\t---------"); err != nil {
				return err
			}
			for _, d := range domains {
				lastSeen := "-"
				if !d.LastSeen.IsZero() {
					lastSeen = d.LastSeen.Format("Jan 02 15:04:05")
				}
				if _, err := fmt.Fprintf(tw, "%s\t%d\t%s\n", d.Domain, d.Count, lastSeen); err != nil {
					return err
				}
			}
			return nil
		},
	}

	c.Flags().IntVar(&top, "top", 20, "show the top N FQDNs by hit count")
	c.Flags().StringVar(&format, "format", "text", "output format (text|json)")

	return c
}
