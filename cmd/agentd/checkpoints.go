package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	gitpkg "github.com/syhgorath/agatha/internal/git"
)

// checkpointRetention, checkpoint referanslarının saklanma süresidir
// (policy.default.yaml: store.checkpoint_retention.max_age_days).
const checkpointRetention = 7 * 24 * time.Hour

func openCheckpointer(ctx context.Context, workspace string, env runEnv) (*gitpkg.Checkpointer, bool) {
	root, err := filepath.Abs(workspace)
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return nil, false
	}
	cp, err := gitpkg.New(ctx, root, "manual")
	if err != nil {
		fmt.Fprintln(env.stderr, "checkpoint kullanılamıyor:", err)
		return nil, false
	}
	return cp, true
}

// runCheckpoints, workspace'in checkpoint'lerini listeler.
func runCheckpoints(ctx context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd checkpoints", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	workspace := fl.String("workspace", ".", "workspace dizini")
	session := fl.String("session", "", "yalnızca bu oturumun checkpoint'leri")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	cp, ok := openCheckpointer(ctx, *workspace, env)
	if !ok {
		return 1
	}
	list, err := cp.List(ctx, *session)
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	if len(list) == 0 {
		fmt.Fprintln(env.stdout, "checkpoint yok")
		return 0
	}
	for _, c := range list {
		fmt.Fprintf(env.stdout, "%s  %s  %-16s  %s\n", c.Created.Local().Format("2006-01-02 15:04:05"), c.Ref, c.SessionID, c.Reason)
	}
	return 0
}

// runRollback, workspace'i bir checkpoint'e döndürür. Dönmeden önce mevcut
// hal de yedeklenir; böylece geri alma işleminin kendisi de geri alınabilir.
func runRollback(ctx context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd rollback", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	workspace := fl.String("workspace", ".", "workspace dizini")
	yes := fl.Bool("yes", false, "onay sormadan geri al")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if fl.NArg() != 1 {
		fmt.Fprintln(env.stderr, "Kullanım: agentd rollback [--workspace dizin] [--yes] <ref>   (ref'ler için: agentd checkpoints)")
		return 2
	}
	ref := fl.Arg(0)
	cp, ok := openCheckpointer(ctx, *workspace, env)
	if !ok {
		return 1
	}

	if !*yes {
		if code := confirm(env, fmt.Sprintf("Workspace %s checkpoint'ine döndürülecek; o andan sonraki değişiklikler geri alınacak (mevcut hal önce yedeklenir). Devam edilsin mi?", ref)); code != 0 {
			return code
		}
	}

	backup, err := cp.Create(ctx, "before rollback to "+ref)
	if err != nil {
		fmt.Fprintln(env.stderr, "mevcut hal yedeklenemedi, geri alma yapılmadı:", err)
		return 1
	}
	paths, err := cp.Rollback(ctx, ref)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return 1
		}
		fmt.Fprintln(env.stderr, "geri alma başarısız:", err)
		fmt.Fprintln(env.stderr, "geri almadan önceki hal:", backup)
		return 1
	}
	if len(paths) == 0 {
		fmt.Fprintln(env.stdout, "değişiklik yok; workspace zaten bu checkpoint'teki halde")
	} else {
		fmt.Fprintf(env.stdout, "geri alındı (%d yol): %s\n", len(paths), strings.Join(paths, ", "))
	}
	fmt.Fprintln(env.stdout, "geri almadan önceki hal yedeklendi:", backup)
	return 0
}

// confirm, soruyu terminalde sorar; kullanıcı onaylarsa 0, yoksa çıkış kodunu döner.
func confirm(env runEnv, question string) int {
	if !env.interactive {
		fmt.Fprintln(env.stderr, "terminal yok; onaylamak için --yes kullanın")
		return 2
	}
	fmt.Fprint(env.stderr, question+" [e/H] > ")
	line, _ := bufio.NewReader(env.stdin).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(line)); a != "e" && a != "evet" && a != "y" && a != "yes" {
		fmt.Fprintln(env.stderr, "iptal edildi")
		return 1
	}
	return 0
}
