package main

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"

	"github.com/syhgorath/agatha/internal/mcp"
	"github.com/syhgorath/agatha/internal/redact"
)

// runMCP, bu workspace'te açılacak MCP sunucularını başlatıp araçlarını ve
// izin durumlarını gösterir; yapılandırmayı denemek içindir:
//
//	agentd mcp [--workspace dizin] [--mcp-config dosya] list
func runMCP(ctx context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd mcp", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	workspace := fl.String("workspace", ".", "workspace dizini")
	cfgPath := fl.String("mcp-config", envOr("AGENTD_MCP_CONFIG", dataPath("mcp.json")), "MCP sunucu yapılandırması (env AGENTD_MCP_CONFIG)")
	fl.Usage = func() {
		fmt.Fprintln(env.stderr, "Kullanım: agentd mcp [--workspace dizin] [--mcp-config dosya] list")
		fl.PrintDefaults()
	}
	if err := fl.Parse(args); err != nil {
		return 2
	}
	rest := fl.Args()
	if len(rest) == 0 {
		rest = []string{"list"}
	}
	if len(rest) != 1 || rest[0] != "list" {
		fl.Usage()
		return 2
	}
	root, err := filepath.Abs(*workspace)
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	cfg, err := mcp.Load(*cfgPath)
	if err != nil {
		fmt.Fprintln(env.stderr, "MCP yapılandırması okunamadı:", err)
		return 1
	}
	if cfg == nil {
		fmt.Fprintln(env.stdout, "MCP yapılandırması yok:", *cfgPath)
		return 0
	}
	servers := cfg.ForWorkspace(root)
	if len(servers) == 0 {
		fmt.Fprintln(env.stdout, "bu workspace için tanımlı MCP sunucusu yok:", root)
		return 0
	}
	set, errs := mcp.Open(ctx, servers, mcp.OpenOptions{Dir: root, DefaultTimeout: cfg.Timeout(), ClientVersion: Version, Redactor: redact.New()})
	defer set.Close()
	for _, srv := range set.Servers {
		fmt.Fprintf(env.stdout, "%s (protokol %s)\n", srv.Name(), srv.Version())
		n := 0
		for _, t := range set.Tools {
			if t.Server() != srv.Name() {
				continue
			}
			n++
			perm := "her çağrıda onay"
			if t.Allowed() {
				perm = "onaysız (allow)"
			}
			fmt.Fprintf(env.stdout, "  %-40s %s\n", t.Key(), perm)
		}
		if n == 0 {
			fmt.Fprintln(env.stdout, "  (araç yok)")
		}
	}
	for _, err := range errs {
		fmt.Fprintln(env.stderr, "açılamadı:", err)
	}
	if len(errs) > 0 {
		return 1
	}
	return 0
}
