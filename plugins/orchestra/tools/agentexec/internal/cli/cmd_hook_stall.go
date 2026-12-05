package cli

import (
	"encoding/json"
	"time"

	"github.com/spf13/cobra"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/stall"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/transcript"
)

// hookStallRegisterCmd records an agent the main loop spawned in the
// session's stall ledger. The hooks module calls it from agent.spawn, so it
// exits 0 on a failed write and prints the reason (the module then treats
// the agent as unwatched). With the watch off it writes nothing.
func hookStallRegisterCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "stall-register --session ID --agent ID [--type T] [--description D] [--background] [--prompt TEXT]",
		Short: "record a spawned agent in the session's stall ledger (used by the orchestra hooks module)",
		Args:  cobra.NoArgs,
	}
	session := cmd.Flags().String("session", "", "the Claude Code session id")
	agent := cmd.Flags().String("agent", "", "the spawned agent's id")
	typ := cmd.Flags().String("type", "", "the agent type")
	desc := cmd.Flags().String("description", "", "the Agent call's description")
	background := cmd.Flags().Bool("background", false, "the agent runs in the background")
	prompt := cmd.Flags().String("prompt", "", "the agent's prompt; naming the handoff the watch wrote for a stall it told (and nobody acked, resumed or saw recover since) links the agent as that agent's replacement")
	_ = cmd.MarkFlagRequired("session")
	_ = cmd.MarkFlagRequired("agent")
	cmd.RunE = func(c *cobra.Command, _ []string) error {
		if !stall.ValidID(*session) {
			return exitf(2, "hook stall-register: invalid --session: %q", *session)
		}
		if !stall.ValidID(*agent) {
			return exitf(2, "hook stall-register: invalid --agent: %q", *agent)
		}
		out := map[string]any{}
		// the watch is off: nothing is kept for it
		if cfg, _ := config.Resolve(); stall.SettingsFrom(cfg).Off {
			out["off"] = true
			return json.NewEncoder(c.OutOrStdout()).Encode(out)
		}
		e, err := stall.Register(stall.Spawn{
			Session: *session, Agent: *agent, Type: *typ, Description: *desc,
			Prompt: *prompt, Background: *background, At: time.Now(),
		})
		if err != nil {
			out["reason"] = err.Error()
		} else {
			out["agent"] = e.Agent
			out["attempt"] = e.Attempt
			if e.Replaces != "" {
				out["replaces"] = e.Replaces
			}
		}
		return json.NewEncoder(c.OutOrStdout()).Encode(out)
	}
	return cmd
}

// hookStallCheckCmd judges the session's live ledger entries and prints the
// actions the module takes (one JSON line). The module calls it once a
// minute; a session without a ledger prints watching 0 at once. A reason in
// the line means the ledger could not be read or written: the module then
// keeps its own count instead of the watching printed.
func hookStallCheckCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "stall-check --session ID [--agents JSON] [--touch]",
		Short: "judge the session's spawned agents for stalls and print the actions (used by the orchestra hooks module)",
		Args:  cobra.NoArgs,
	}
	session := cmd.Flags().String("session", "", "the Claude Code session id")
	agents := cmd.Flags().String("agents", "[]", "the session's agents as $.agent.list() gives them: [{id, status, parentId, cwd}]")
	touch := cmd.Flags().Bool("touch", false, "judge nothing; record the check's time and note a suspension, as a check would (the session is not watched: a -p run, or no screen yet)")
	_ = cmd.MarkFlagRequired("session")
	cmd.RunE = func(c *cobra.Command, _ []string) error {
		if !stall.ValidID(*session) {
			return exitf(2, "hook stall-check: invalid --session: %q", *session)
		}
		if *touch {
			out := map[string]any{"watching": 0, "actions": []stall.Action{}}
			if cfg, _ := config.Resolve(); stall.SettingsFrom(cfg).Off {
				out["off"] = true
				return json.NewEncoder(c.OutOrStdout()).Encode(out)
			}
			if err := stall.Touch(*session, time.Now()); err != nil {
				out["reason"] = err.Error()
			}
			return json.NewEncoder(c.OutOrStdout()).Encode(out)
		}
		var states []stall.AgentState
		if err := json.Unmarshal([]byte(*agents), &states); err != nil {
			return exitf(2, "hook stall-check: invalid --agents: %v", err)
		}
		cfg, _ := config.Resolve()
		settings := stall.SettingsFrom(cfg)
		now := time.Now()
		dir, _ := transcript.SubagentsDir(transcript.Roots("", ""), *session)
		res, err := stall.Check(*session, states, settings, stall.Env{
			Now:          now,
			SubagentsDir: dir,
			WriteHandoff: stall.FileHandoffWriter(*session, dir, stall.ExecRunner, now, now.Add(stall.ProbeBudget)),
		})
		out := map[string]any{"watching": res.Watching, "actions": res.Actions}
		if err != nil {
			out["reason"] = err.Error()
		}
		return json.NewEncoder(c.OutOrStdout()).Encode(out)
	}
	return cmd
}

// hookStallAckCmd is the instructor's "leave it": a stalled agent judged
// busy is not reported again, to the instructor or the person, for the
// given minutes. The stall prompt names the exact command.
func hookStallAckCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "stall-ack --session ID --agent ID [--minutes N]",
		Short: "hold off the stall watch for an agent judged legitimately busy",
		Args:  cobra.NoArgs,
	}
	session := cmd.Flags().String("session", "", "the Claude Code session id")
	agent := cmd.Flags().String("agent", "", "the agent id")
	minutes := cmd.Flags().Float64("minutes", 60, "how long the agent may stay silent before it is reported again")
	_ = cmd.MarkFlagRequired("session")
	_ = cmd.MarkFlagRequired("agent")
	cmd.RunE = func(c *cobra.Command, _ []string) error {
		if !stall.ValidID(*session) || !stall.ValidID(*agent) {
			return exitf(2, "hook stall-ack: invalid --session or --agent")
		}
		if *minutes <= 0 {
			return exitf(2, "hook stall-ack: --minutes must be positive")
		}
		ok, err := stall.Ack(*session, *agent, time.Duration(*minutes*float64(time.Minute)), time.Now())
		if err != nil {
			return exitf(1, "hook stall-ack: %v", err)
		}
		if !ok {
			return exitf(1, "hook stall-ack: %s is not a watched agent of session %s", *agent, *session)
		}
		_, _ = c.OutOrStdout().Write([]byte("orchestra stall watch: holding off " + *agent + "\n"))
		return nil
	}
	return cmd
}
