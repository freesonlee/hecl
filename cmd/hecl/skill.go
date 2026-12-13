package main

import (
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"

	"github.com/freesonlee/hecl/skill"
)

// installSkill writes the embedded skill into agent skill directories.
func installSkill(args []string) int {
	var dirs list
	fl := flag.NewFlagSet("skill", flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	fl.Var(&dirs, "dir", "")
	if len(args) == 0 || args[0] != "install" || fl.Parse(args[1:]) != nil || fl.NArg() != 0 {
		fmt.Fprint(os.Stderr, "usage: hecl skill install [--dir DIR]...\n")
		return 2
	}
	if len(dirs) == 0 {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		// Claude Code always; the shared directory only if already in use.
		dirs = list{filepath.Join(home, ".claude", "skills")}
		if _, err := os.Stat(filepath.Join(home, ".agents")); err == nil {
			dirs = append(dirs, filepath.Join(home, ".agents", "skills"))
		}
	}
	for _, dir := range dirs {
		if err := writeSkill(dir); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		fmt.Println("installed skill into", filepath.Join(dir, "hecl"))
	}
	return 0
}

func writeSkill(dir string) error {
	return fs.WalkDir(skill.Files, "hecl", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := skill.Files.ReadFile(name)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if path.Ext(name) == ".sh" {
			mode = 0o755
		}
		return os.WriteFile(target, data, mode)
	})
}
