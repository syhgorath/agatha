package main

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"

	"github.com/syhgorath/agatha/internal/store"
)

// runMemory, workspace'in proje hafızasını (remember notlarını) yönetir:
//
//	agentd memory [--workspace dizin] list
//	agentd memory [--workspace dizin] forget <id>
//	agentd memory [--workspace dizin] clear --yes
func runMemory(ctx context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd memory", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	workspace := fl.String("workspace", ".", "workspace dizini")
	dbPath := fl.String("db", envOr("AGENTD_DB_PATH", dataPath("agatha.db")), "SQLite veritabanı (env AGENTD_DB_PATH)")
	yes := fl.Bool("yes", false, "clear için onay")
	fl.Usage = func() {
		fmt.Fprintln(env.stderr, "Kullanım: agentd memory [--workspace dizin] list | forget <id> | clear --yes")
		fl.PrintDefaults()
	}
	if err := fl.Parse(args); err != nil {
		return 2
	}
	rest := fl.Args()
	if len(rest) == 0 {
		rest = []string{"list"}
	}
	// "clear --yes" gibi alt komuttan sonra gelen bayraklar da kabul edilir.
	if len(rest) > 1 {
		if err := fl.Parse(rest[1:]); err != nil {
			return 2
		}
		rest = append(rest[:1], fl.Args()...)
	}
	root, err := filepath.Abs(*workspace)
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	// agent.Build da workspace'i filepath.Abs ile kaydeder; aynı anahtar kullanılmalı.
	st, err := store.Open(ctx, *dbPath)
	if err != nil {
		fmt.Fprintln(env.stderr, "veritabanı açılamadı:", err)
		return 1
	}
	defer st.Close()

	switch rest[0] {
	case "list":
		notes, err := st.ListMemory(ctx, root, 0)
		if err != nil {
			fmt.Fprintln(env.stderr, err)
			return 1
		}
		if len(notes) == 0 {
			fmt.Fprintln(env.stdout, "bu workspace için kayıtlı not yok")
			return 0
		}
		for _, n := range notes {
			fmt.Fprintf(env.stdout, "%s  %s  %s\n", n.ID, n.CreatedAt.Local().Format("2006-01-02 15:04"), n.Note)
		}
		return 0
	case "forget":
		if len(rest) != 2 {
			fl.Usage()
			return 2
		}
		if err := st.DeleteMemory(ctx, root, rest[1]); err != nil {
			fmt.Fprintln(env.stderr, err)
			return 1
		}
		fmt.Fprintln(env.stdout, "not silindi:", rest[1])
		return 0
	case "clear":
		if !*yes {
			fmt.Fprintln(env.stderr, "bu workspace'in tüm notları silinecek; onaylamak için --yes ekleyin")
			return 2
		}
		n, err := st.ClearMemory(ctx, root)
		if err != nil {
			fmt.Fprintln(env.stderr, err)
			return 1
		}
		fmt.Fprintf(env.stdout, "%d not silindi\n", n)
		return 0
	}
	fl.Usage()
	return 2
}
