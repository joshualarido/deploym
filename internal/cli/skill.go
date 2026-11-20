package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"scarlet/internal/skill"
)

func skillCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "skill",
		Short: "Install the agent skill that makes a repo deployable with scarlet",
		Long: `The scarlet skill teaches a coding agent (Claude Code and other agents that read
SKILL.md files) what an image needs to work with scarlet, and how to use
` + "`scarlet check --json`" + ` to find and fix what doesn't.

After installing, ask your agent something like "make this repo deployable with scarlet".`,
	}
	var project bool
	var dir string
	install := &cobra.Command{
		Use:   "install",
		Short: "Write the skill to ~/.claude/skills/scarlet (or the repo with --project)",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			target := dir
			switch {
			case target != "":
			case project:
				root, err := repoRoot()
				if err != nil {
					return err
				}
				target = skill.ProjectDir(root)
			default:
				g, err := skill.GlobalDir()
				if err != nil {
					return err
				}
				target = g
			}
			p, err := skill.Install(target, Version)
			if err != nil {
				return err
			}
			fmt.Println(sOK.Render("✓ ") + "Installed the scarlet skill at " + p)
			if project {
				fmt.Println(sDim.Render("  Commit it so everyone working on the repo gets it."))
			}
			fmt.Println(sDim.Render("  Ask your agent: \"make this repo deployable with scarlet\". `scarlet update` keeps the global copy current."))
			return nil
		},
	}
	install.Flags().BoolVar(&project, "project", false, "install into this repo's .claude/skills instead of your home directory")
	install.Flags().StringVar(&dir, "dir", "", "install into this skills directory (for agents that look elsewhere)")

	show := &cobra.Command{
		Use:   "show",
		Short: "Print the skill (to paste into an agent that doesn't read SKILL.md files)",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			_, err := os.Stdout.Write(skill.Content(Version))
			return err
		},
	}
	refresh := &cobra.Command{
		Use:    "refresh",
		Short:  "Update the global skill if scarlet installed it (run by `scarlet update`)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			if p, err := skill.Refresh(Version); err == nil {
				fmt.Println(sOK.Render("✓ ") + "Updated the scarlet skill at " + p)
			}
			return nil
		},
	}
	c.AddCommand(install, show, refresh)
	return c
}
