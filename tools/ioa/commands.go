package ioa

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/chainreactors/cyber/core/collaboration"
	"github.com/chainreactors/cyber/core/operation"
	"github.com/chainreactors/cyber/core/telemetry"
	coretool "github.com/chainreactors/cyber/core/tool"
	ioaclient "github.com/chainreactors/ioa/client"
	"github.com/chainreactors/ioa/protocols"
	goflags "github.com/jessevdk/go-flags"
)

const disableSendEnv = "CYBER_IOA_SEND_DISABLED"

// spaceBinding holds the current space ID shared across all IOA commands.
type spaceBinding struct {
	mu      sync.RWMutex
	spaceID string
}

func (b *spaceBinding) get() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.spaceID
}

func (b *spaceBinding) set(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spaceID = id
}

// Serialize switching the receive subscription and publishing the command binding.
func (b *spaceBinding) change(ctx context.Context, id string, before func(context.Context, string) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if before != nil {
		if err := before(ctx, id); err != nil {
			return err
		}
	}
	b.spaceID = id
	return nil
}

func (b *spaceBinding) initialize(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.spaceID == "" {
		b.spaceID = id
	}
}

func NewCommands(client protocols.ClientAPI, nodeName string, meta map[string]any) []coretool.Command {
	root := &rootCommand{client: client, binding: &spaceBinding{}, nodeName: nodeName, meta: meta}
	return root.commands()
}

func (root *rootCommand) commands() []coretool.Command {
	return []coretool.Command{
		{
			Name: "ioa", Usage: root.Usage(),
			DescriptionPath: "cyber://skills/ioa/SKILL.md",
			Run:             root.Run,
		},
	}
}

// rootCommand dispatches `ioa <space|send|read> ...`. send/read are delegated
// to the ioa instance's client CLI (go-flags based) with the bound space
// injected; space keeps cyber's current-space binding semantics.
type rootCommand struct {
	beforeSpace  func(context.Context, string) error
	client       protocols.ClientAPI
	binding      *spaceBinding
	nodeName     string
	meta         map[string]any
	targetActive func(string) bool
}

func (c *rootCommand) Usage() string {
	return `ioa - shared history and direct agent messages

  ioa send <recipient> "message"                  Send to the recipient's Session ID or unique name
  ioa send <recipient> "message" --ref-messages ID  Reply to a recorded message
  ioa send <recipient> "message" --interrupt      Redirect current work; commands keep running
  ioa read --all [--after ID] [--limit N]        Recover prior context
  ioa space <name> <description>                Switch the shared space

The configured space is already joined. New messages arrive automatically.
Call the inbox_wait tool to wait; no polling or extra listener is needed.
Names are local to a node; use --ref-nodes ID to address another node.
The current session is set automatically as the sender. Its Session ID cannot be the local recipient.
Send returns a saved message ID, not a delivery receipt. If no live session on this node accepts
the target, the result JSON gains a delivery_warning field: the record was saved to IOA only and
will not enter any current turn. A participant address waits for that participant's next run; a
parked or finished intent is not reopened or started by a message. Re-read the current address and
state before resending.

Advanced: send --content JSON; send <protocol> --help; read --help;
space list|nodes|topics. Reference: cyber://skills/ioa/SKILL.md`
}

func (c *rootCommand) Run(ctx context.Context, execution *coretool.Execution) (_ any, err error) {
	defer telemetry.RecoverAsError("ioa", &err)
	args := execution.Args
	if len(args) == 0 {
		fmt.Fprint(execution.Stdout, c.Usage())
		return nil, nil
	}
	switch args[0] {
	case "space":
		return nil, c.runSpace(ctx, execution, args[1:])
	case "send":
		// Only the host's per-turn ToolEnv may restrict direct sending. A
		// process-wide environment variable is inherited from wherever the
		// binary happened to start, not an operator decision for this session.
		if slices.Contains(operation.ToolEnvFromContext(ctx), disableSendEnv+"=1") {
			slog.Warn("ioa direct send disabled for this invocation", "env", disableSendEnv, "session_id", operation.InvocationFromContext(ctx).SessionID)
			return nil, errors.New("direct IOA sending is disabled for this session")
		}
		return nil, c.dispatchCLI(ctx, execution, args)
	case "read":
		return nil, c.dispatchCLI(ctx, execution, args)
	default:
		fmt.Fprint(execution.Stdout, c.Usage())
		return nil, fmt.Errorf("ioa: unknown subcommand %q", args[0])
	}
}

// dispatchCLI runs send/read through the ioa instance's client CLI with the
// current space injected as --space.
func (c *rootCommand) dispatchCLI(ctx context.Context, execution *coretool.Execution, args []string) error {
	spaceID := c.binding.get()
	if spaceID == "" {
		return fmt.Errorf("no space joined. Use ioa space <name> <description> first")
	}
	if err := ensureNode(ctx, c.client, c.nodeName, c.meta); err != nil {
		return err
	}
	target := ""
	var delivery struct {
		Target    string `long:"target-session" description:"Recipient's Session ID or unique name (also accepted as first positional argument)"`
		Interrupt bool   `long:"interrupt" description:"Redirect current work without canceling the task or running commands"`
	}
	opts := &ioaclient.CommandOptions{}
	parser := ioaclient.NewCommandParser(opts)
	send := parser.Find("send")
	if _, err := send.AddGroup("Session delivery", "", &delivery); err != nil {
		return err
	}
	// Normalize the short form for the SDK. Two positional values mean a peer
	// and text; otherwise preserve registered protocol commands.
	if args[0] == "send" && len(args) > 1 && !strings.HasPrefix(args[1], "-") {
		plain := len(args) > 2 && !strings.HasPrefix(args[2], "-")
		if plain || send.Find(args[1]) == nil {
			target = args[1]
			if strings.TrimSpace(target) == "" {
				return fmt.Errorf("recipient cannot be empty: ioa send <session> \"message\"")
			}
			if plain {
				body, _ := json.Marshal(map[string]string{"text": args[2]})
				args = append([]string{"send", "--content", string(body)}, args[3:]...)
			} else {
				if len(args) == 2 {
					return fmt.Errorf("message required: ioa send %s \"message\"", target)
				}
				args = append([]string{"send"}, args[2:]...)
			}
		}
	}

	full := append([]string{args[0], "--space", spaceID}, args[1:]...)
	remaining, err := parser.ParseArgs(full)
	if err != nil {
		var flagErr *goflags.Error
		if errors.As(err, &flagErr) && flagErr.Type == goflags.ErrHelp {
			_, err = fmt.Fprint(execution.Stdout, flagErr.Message)
			return err
		}
		return fmt.Errorf("ioa %s: %w", args[0], err)
	}
	if target != "" && delivery.Target != "" {
		return fmt.Errorf("specify one recipient: ioa send <session> \"message\"")
	}
	if args[0] == "send" && delivery.Target == "" && send.FindOptionByLongName("target-session").IsSet() {
		return fmt.Errorf("recipient cannot be empty: ioa send <session> \"message\"")
	}
	if target == "" {
		target = delivery.Target
	}
	if len(remaining) > 0 {
		return fmt.Errorf("ioa %s: unknown subcommand or argument %q", args[0], remaining[0])
	}
	client := c.client
	if args[0] == "send" {
		client = sessionSender{ClientAPI: c.client, source: operation.InvocationFromContext(ctx).SessionID, target: target, interrupt: delivery.Interrupt}
	}
	warnSavedOnly := args[0] == "send" && target != "" && strings.TrimSpace(opts.Send.RefNodes) == "" &&
		c.targetActive != nil && !c.targetActive(target)
	if !warnSavedOnly {
		return ioaclient.Dispatch(ctx, client, c.nodeName, opts, parser.Active, execution.Stdout)
	}
	var result bytes.Buffer
	if err := ioaclient.Dispatch(ctx, client, c.nodeName, opts, parser.Active, &result); err != nil {
		return err
	}
	note := fmt.Sprintf("no running session on this node uniquely accepts %q. The message was saved to IOA only: it will not enter any current turn. A participant address (e.g. pt_in_x) is read by that participant's next run, if any; a parked or finished intent is not started or reopened by a message. If several sessions share a name, use the exact session ID from /participants. Re-read the recipient's current address and state before resending.", target)
	// Keep the SDK's reply parseable: agents can read delivery_warning from the
	// same JSON object instead of choking on a plain-text line after it.
	var object map[string]any
	decoder := json.NewDecoder(bytes.NewReader(result.Bytes()))
	decoder.UseNumber()
	if err := decoder.Decode(&object); err == nil && object != nil {
		object["delivery_warning"] = note
		encoded, err := json.MarshalIndent(object, "", "  ")
		if err != nil {
			return err
		}
		_, err = execution.Stdout.Write(append(encoded, '\n'))
		return err
	}
	if _, err := execution.Stdout.Write(result.Bytes()); err != nil {
		return err
	}
	_, err = fmt.Fprintf(execution.Stdout, "\nwarning: %s\n", note)
	return err
}

// runSpace handles join (ioa CLI positional syntax) plus cyber's
// binding-aware extras (list/nodes/topics).
func (c *rootCommand) runSpace(ctx context.Context, execution *coretool.Execution, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "list", "ls":
			return c.execList(ctx, execution.Stdout)
		case "nodes":
			return c.execNodes(ctx, execution.Stdout)
		case "topics":
			return c.execTopics(ctx, execution.Stdout)
		}
	}

	opts := &ioaclient.CommandOptions{}
	parser := ioaclient.NewCommandParser(opts)
	if _, err := parser.ParseArgs(append([]string{"space"}, args...)); err != nil {
		return fmt.Errorf("ioa space: %w\nusage: ioa space <name> <description> [--tag t]", err)
	}
	if err := ensureNode(ctx, c.client, c.nodeName, c.meta); err != nil {
		return err
	}
	info, startMsgs, err := ioaclient.JoinSpace(ctx, c.client, c.nodeName,
		opts.Space.Positional.Name, opts.Space.Positional.Description, opts.Space.Tags...)
	if err != nil {
		return err
	}
	if err := c.binding.change(ctx, info.ID, c.beforeSpace); err != nil {
		return err
	}
	return writeJSON(execution.Stdout, struct {
		protocols.SpaceInfo
		StartMessages []protocols.Message `json:"start_messages"`
	}{info, startMsgs})
}

func (c *rootCommand) execList(ctx context.Context, writer io.Writer) error {
	type lister interface {
		ListSpaces(ctx context.Context) ([]protocols.SpaceInfo, error)
	}
	l, ok := c.client.(lister)
	if !ok {
		return fmt.Errorf("ioa space list: not supported by this client")
	}
	spaces, err := l.ListSpaces(ctx)
	if err != nil {
		return err
	}
	return writeJSON(writer, spaces)
}

func (c *rootCommand) execNodes(ctx context.Context, writer io.Writer) error {
	spaceID := c.binding.get()
	if spaceID == "" {
		return fmt.Errorf("no space joined. Use ioa space <name> <description> first")
	}
	type infoGetter interface {
		GetSpaceInfo(ctx context.Context, spaceID string) (protocols.SpaceInfo, error)
	}
	g, ok := c.client.(infoGetter)
	if !ok {
		return fmt.Errorf("ioa space nodes: not supported by this client")
	}
	info, err := g.GetSpaceInfo(ctx, spaceID)
	if err != nil {
		return err
	}
	return writeJSON(writer, info.Nodes)
}

func (c *rootCommand) execTopics(ctx context.Context, writer io.Writer) error {
	spaceID := c.binding.get()
	if spaceID == "" {
		return fmt.Errorf("no space joined. Use ioa space <name> <description> first")
	}
	if err := ensureNode(ctx, c.client, c.nodeName, c.meta); err != nil {
		return err
	}
	messages, err := c.client.Read(ctx, spaceID, protocols.ReadOptions{All: true})
	if err != nil {
		return err
	}
	var topics []protocols.Message
	for _, msg := range messages {
		if len(msg.Refs.Messages) == 0 && len(msg.Refs.Nodes) == 0 {
			topics = append(topics, msg)
		}
	}
	return writeJSON(writer, topics)
}

type autoRegisterer interface {
	EnsureRegistered(ctx context.Context, name, description string, meta map[string]any) error
}

func ensureNode(ctx context.Context, client protocols.ClientAPI, name string, meta map[string]any) error {
	if client.NodeID() != "" {
		return nil
	}
	if name == "" {
		name = "cyber-agent"
	}
	if meta == nil {
		meta = map[string]any{}
	}
	if ar, ok := client.(autoRegisterer); ok {
		return ar.EnsureRegistered(ctx, name, "", meta)
	}
	_, err := client.RegisterNode(ctx, name, "", meta)
	return err
}

func writeJSON(writer io.Writer, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = writer.Write(data)
	return err
}

// sessionSender adds execution provenance to all SDK send protocols.
type sessionSender struct {
	protocols.ClientAPI
	source, target string
	interrupt      bool
}

func (c sessionSender) Send(ctx context.Context, space string, body protocols.SendMessage) (protocols.Message, error) {
	if c.source != "" && c.source == c.target &&
		(body.Refs == nil || len(body.Refs.Nodes) == 0 || slices.Contains(body.Refs.Nodes, c.NodeID())) {
		return protocols.Message{}, errors.New("recipient is the current session; specify a different recipient")
	}
	// The invocation owns provenance. CLI --meta may carry other applications'
	// keys, but cannot forge lifecycle events or another session's identity.
	meta := collaboration.Envelope{
		Version: collaboration.Version, Event: collaboration.Message, ID: protocols.NewID(),
		Source: collaboration.Address{SessionID: c.source},
		Target: collaboration.Address{SessionID: c.target}, Interrupt: c.interrupt,
	}.Meta()
	for key, value := range body.Meta {
		if !collaboration.IsField(key) {
			meta[key] = value
		}
	}
	if c.target != "" {
		if body.Refs == nil {
			body.Refs = &protocols.Ref{}
		} else {
			refs := *body.Refs
			body.Refs = &refs
		}
		if len(body.Refs.Nodes) == 0 {
			body.Refs.Nodes = []string{c.NodeID()}
		}
	}
	body.Meta = meta
	return c.ClientAPI.Send(ctx, space, body)
}
