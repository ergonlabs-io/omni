package bridge

import (
	"context"
	"encoding/json"
	"errors"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/event"
)

// ScheduleServer is what a native session calls the schedule tools' server. Being
// under omni. no file can take the name.
const ScheduleServer = "omni.schedule"

// The tools of that server.
const (
	ToolScheduleCreate = "schedule_create"
	toolScheduleList   = "schedule_list"
	toolSchedulePause  = "schedule_pause"
	toolScheduleDelete = "schedule_delete"
)

// Schedules is the daemon's side of the schedule tools, for the one session that holds
// them. It answers in JSON for the model. Who is calling is what it already is, so
// nothing here can speak for another session.
type Schedules interface {
	// Create makes a schedule, for a call that has been let through.
	Create(ctx context.Context, call event.ToolCallID, args json.RawMessage) (string, error)
	List(ctx context.Context) (string, error)
	Pause(ctx context.Context, id string) (string, error)
	Delete(ctx context.Context, id string) (string, error)
}

const (
	scheduleCreateSchema = `{"type":"object","additionalProperties":false,"required":["prompt"],"properties":{` +
		`"prompt":{"type":"string","description":"What the session will be given. It can't be changed later."},` +
		`"title":{"type":"string","description":"A short name for the schedule in the person's own words, such as \"Monday check of the Desktop mess folder\": up to 60 characters, one line, with no quote marks. The person sees it on the ask and in their list of schedules."},` +
		`"check":{"type":"string","description":"With cron, a command to run at each time, in this session's sandbox with no network and no model call. The prompt only runs when it finds something, and what it printed comes with it. It can't be changed later."},` +
		`"wake":{"type":"string","enum":["change","exit","success","failure"],"description":"What a check has to find: its exit code or output changed (the default), its exit code changed, it exited 0, or it didn't."},` +
		`"at":{"type":"string","description":"An RFC 3339 time, to run once."},` +
		`"in":{"type":"string","description":"A duration such as 10m, to run once that far from now."},` +
		`"cron":{"type":"string","description":"Five fields, to run again and again."},` +
		`"timeZone":{"type":"string","description":"An IANA zone for cron. This machine's if left out."},` +
		`"onMissed":{"type":"string","enum":["run","skip"],"description":"Whether a time missed while the machine slept runs once late."},` +
		`"expiresIn":{"type":"string","description":"How long a cron schedule lasts: 7 days if left out, 30 days (720h) at most. Say it to the person."},` +
		`"maxTokensPerFiring":{"type":"integer"},` +
		`"maxTokensTotal":{"type":"integer"},` +
		`"newSession":{"type":"boolean","description":"Run in a new session with this one's folders and model, not in this one."}}}`
	scheduleRefSchema = `{"type":"object","additionalProperties":false,"required":["id"],"properties":{"id":{"type":"string"}}}`
)

// ScheduleDoing is what a call of one of the schedule tools is, in plain words, for
// its row. "" for a name that is not one of them.
func ScheduleDoing(tool string) string {
	switch tool {
	case ToolScheduleCreate:
		return "Setting up a schedule"
	case toolScheduleList:
		return "Looking at its schedules"
	case toolSchedulePause:
		return "Pausing a schedule"
	case toolScheduleDelete:
		return "Deleting a schedule"
	}
	return ""
}

// scheduleTools is all of it. Nothing here resumes or extends a schedule: those are
// approving it again, which is a person's.
var scheduleTools = []struct {
	name, description, schema string
	run                       func(context.Context, Schedules, event.ToolCallID, json.RawMessage) (string, error)
}{
	{
		ToolScheduleCreate,
		"Ask to run a prompt later, with a short title the person would give it: once, with at or in, or again and again, with cron. With check it is a watch, which costs no model call until the command finds something. A person has to approve it, unless it is a one-shot under an hour with a person here. A cron schedule ends: after expiresIn, or 7 days if that is left out, so \"every Monday\" with no expiresIn runs once. If the person names an end or a length (\"until the end of January\", \"for a month\"), set expiresIn to reach it, up to 30 days (720h). If that is further off, set 720h and tell them schedules end after 30 days at most, with the date it ends. When it is made, tell the person the end date the answer gives, for example \"I'll check every Monday until 20 Dec\". It only runs while the daemon is running on an awake machine, and a daemon restart holds it until a person resumes it.",
		scheduleCreateSchema,
		func(ctx context.Context, s Schedules, call event.ToolCallID, args json.RawMessage) (string, error) {
			return s.Create(ctx, call, args)
		},
	},
	{
		toolScheduleList,
		"List the schedules this session wrote or that run in it.",
		noSchema,
		func(ctx context.Context, s Schedules, _ event.ToolCallID, args json.RawMessage) (string, error) {
			if err := decode(args, &struct{}{}); err != nil {
				return "", err
			}
			return s.List(ctx)
		},
	},
	{
		toolSchedulePause,
		"Pause a schedule this session wrote. Only a person can resume it.",
		scheduleRefSchema,
		func(ctx context.Context, s Schedules, _ event.ToolCallID, args json.RawMessage) (string, error) {
			id, err := scheduleID(args)
			if err != nil {
				return "", err
			}
			return s.Pause(ctx, id)
		},
	},
	{
		toolScheduleDelete,
		"Delete a schedule this session wrote.",
		scheduleRefSchema,
		func(ctx context.Context, s Schedules, _ event.ToolCallID, args json.RawMessage) (string, error) {
			id, err := scheduleID(args)
			if err != nil {
				return "", err
			}
			return s.Delete(ctx, id)
		},
	},
}

func scheduleID(args json.RawMessage) (string, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := decode(args, &in); err != nil {
		return "", err
	}
	if in.ID == "" {
		return "", errors.New("id is empty")
	}
	return in.ID, nil
}

// OpenSchedules is a new in-process connection to the schedule tools for one session,
// and only those: no other tool of this package is on it, and nothing it does goes
// through Gate, as what it serves is for a native session, inside the daemon. It says
// no instructions, as a model isn't read any.
func OpenSchedules(s Schedules) sdk.Transport {
	server := sdk.NewServer(&sdk.Implementation{Name: "omni", Version: "1"}, nil)
	for _, t := range scheduleTools {
		server.AddTool(&sdk.Tool{Name: t.name, Description: t.description, InputSchema: json.RawMessage(t.schema)}, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			call, _ := req.Params.GetProgressToken().(string)
			output, err := t.run(ctx, s, event.ToolCallID(call), req.Params.Arguments)
			if err != nil {
				return failure(err.Error()), nil
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: output}}}, nil
		})
	}
	ours, theirs := sdk.NewInMemoryTransports()
	// It ends when the client closes its end, and a connection that fails to start
	// tells the client by closing.
	go func() {
		if session, err := server.Connect(context.Background(), ours, nil); err == nil {
			_ = session.Wait()
		}
	}()
	return theirs
}
