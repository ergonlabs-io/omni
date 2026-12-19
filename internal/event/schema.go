package event

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
)

//go:generate go test -run TestSchemaFileIsCurrent -update .

const jsonSchemaDialect = "https://json-schema.org/draft/2020-12/schema"

// openEnums lists the known values of each open enum. The schema gives them as
// examples, not as an enum, because a client must accept others.
var openEnums = map[reflect.Type][]string{
	reflect.TypeFor[Kind]():             values(slices.Sorted(maps.Keys(bodyTypes))...),
	reflect.TypeFor[MessageSource]():    values(SourceHuman, SourceParent, SourcePeer, SourceSystem),
	reflect.TypeFor[InputMode]():        values(ModeSteer, ModeNow),
	reflect.TypeFor[MessagePhase]():     values(PhaseCommentary, PhaseFinalAnswer),
	reflect.TypeFor[ToolKind]():         values(ToolKindRead, ToolKindEdit, ToolKindDelete, ToolKindMove, ToolKindSearch, ToolKindExecute, ToolKindThink, ToolKindFetch, ToolKindOther),
	reflect.TypeFor[ToolStatus]():       values(ToolPending, ToolInProgress, ToolCompleted, ToolFailed, ToolCancelled, ToolUnknown),
	reflect.TypeFor[ChangeKind]():       values(ChangeAdd, ChangeDelete, ChangeModify, ChangeMove, ChangeCopy, ChangeBinary),
	reflect.TypeFor[StepStatus]():       values(StepPending, StepInProgress, StepCompleted),
	reflect.TypeFor[ApprovalOption]():   values(AllowOnce, AllowAlways, RejectOnce, RejectAlways),
	reflect.TypeFor[ApprovalReason]():   values(ReasonSandboxEscalation, ReasonMCPServer, ReasonMCPTool, ReasonMCPSampling, ReasonMCPElicitation, ReasonSchedule, ReasonPolicy, ReasonAction, ReasonPersonOnly, ReasonSessionStopped, ReasonTurnCompleted, ReasonTurnInterrupted, ReasonTurnFailed, ReasonTreeLimit, ReasonPlanExpired, ReasonCutOff, ReasonStopped),
	reflect.TypeFor[Escalation]():       values(EscalateNetwork, EscalateFull),
	reflect.TypeFor[ConsequenceGrant](): values(GrantSite),
	reflect.TypeFor[ActionClass]():      values(ClassRead, ClassNavigate, ClassDismiss, ClassPress, ClassType, ClassDownload, ClassSubmit, ClassSignIn, ClassSecurity, ClassDelete, ClassPay, ClassCaptcha, ClassTrade, ClassUnknown),
	reflect.TypeFor[ActionTier]():       values(TierBrowse, TierAccounts, TierAsMe, TierFiles, TierPractice, TierUnknown),
	reflect.TypeFor[ActionFlow]():       values(FlowNone, FlowRequest, FlowPage, FlowCrossOrigin, FlowCredential, FlowUnknown),
	reflect.TypeFor[Undo]():             values(UndoYes, UndoMaybeNot, UndoNo, UndoUnknown),
	reflect.TypeFor[ValueLabel]():       values(ValueTyped, ValueAddress, ValueTypedBefore, ValueControl, ValueSavedAs),
	reflect.TypeFor[StepOutcome]():      values(StepDone, StepFailed, StepRefused, StepRejected, StepStopped, StepUnknown),
	reflect.TypeFor[ThreadKind]():       values(ThreadMain, ThreadSubagent, ThreadSide),
	reflect.TypeFor[LinkMethod]():       values(LinkHeader, LinkToolResult, LinkNotification, LinkTaskName, LinkPromptMatch),
	reflect.TypeFor[LinkConfidence]():   values(ConfidenceExact, ConfidenceAmbiguous),
	reflect.TypeFor[FolderAccess]():     values(AccessRW, AccessRO, AccessName),
	reflect.TypeFor[TaintVia]():         values(TaintViaNetwork, TaintViaEgress, TaintViaMCP, TaintViaBrowser, TaintViaFile, TaintViaDocument, TaintViaAttachment, TaintViaParent, TaintViaMessage, TaintViaSkill),
	reflect.TypeFor[TaintKind]():        values(TaintPage, TaintPeer, TaintFile),
	reflect.TypeFor[TaskState]():        values(TaskRunning, TaskCompleted, TaskFailed, TaskCancelled, TaskKilled, TaskLost),
	reflect.TypeFor[ChildState]():       values(ChildRunning, ChildDetached),
	reflect.TypeFor[ResultStatus]():     values(ResultCompleted, ResultFailed, ResultInterrupted, ResultCancelled, ResultOverBudget, ResultCutOff, ResultRefused, ResultNoAnswer),
	reflect.TypeFor[ModelSource]():      values(ModelFromProject),
}

func values[T ~string](known ...T) []string {
	out := make([]string, len(known))
	for i, v := range known {
		out[i] = string(v)
	}
	return out
}

// Schema returns the JSON Schema of a log entry, for clients that generate
// bindings from it. It says the same as the Go types: it is built from them,
// by reflection, and a test keeps the checked-in schema.json current.
//
// The schema enforces the compatibility rules rather than just the shapes. A
// kind or field it doesn't describe is valid, and only a known kind is checked
// against its body.
func Schema() ([]byte, error) {
	g := NewSchemaBuilder()
	g.Of(reflect.TypeFor[Entry]())
	g.Of(reflect.TypeFor[Delta]())
	return json.MarshalIndent(map[string]any{
		"$schema":        jsonSchemaDialect,
		"title":          "omni session log entry",
		"x-item-version": Version,
		"$ref":           "#/$defs/Entry",
		"$defs":          g.Defs(),
	}, "", "  ")
}

// SchemaBuilder describes Go types the way Schema does, for a protocol whose
// messages are built from this package's types. Struct types land in Defs by
// name, so two with the same name must not meet in one builder.
type SchemaBuilder struct {
	gen schemaGen
}

// NewSchemaBuilder returns a builder that already has Item.
func NewSchemaBuilder() *SchemaBuilder {
	g := schemaGen{defs: map[string]any{}}
	g.defs["Item"] = g.item()
	return &SchemaBuilder{gen: g}
}

// Of returns the schema of t, adding what it refers to to Defs.
func (b *SchemaBuilder) Of(t reflect.Type) map[string]any { return b.gen.of(t) }

// Defs returns the definitions Of has added.
func (b *SchemaBuilder) Defs() map[string]any { return b.gen.defs }

type schemaGen struct {
	defs map[string]any
}

// item describes the flat wire form. Each known kind is an if/then, not a
// branch of a oneOf, so that an unknown kind matches nothing and stays valid.
func (g *schemaGen) item() map[string]any {
	item := g.object(reflect.TypeFor[itemHead]())
	var kinds []any
	for _, kind := range slices.Sorted(maps.Keys(bodyTypes)) {
		kinds = append(kinds, map[string]any{
			"if": map[string]any{
				"properties": map[string]any{"kind": map[string]any{"const": kind}},
				"required":   []string{"kind"},
			},
			"then": g.of(bodyTypes[kind].typ),
		})
	}
	item["allOf"] = kinds
	return item
}

func (g *schemaGen) of(t reflect.Type) map[string]any {
	if known, ok := openEnums[t]; ok {
		s := map[string]any{"type": "string", "examples": known}
		if t == reflect.TypeFor[Kind]() {
			s["minLength"] = 1
		}
		return s
	}
	switch t {
	case reflect.TypeFor[json.RawMessage]():
		return map[string]any{}
	case reflect.TypeFor[[]byte]():
		return map[string]any{"type": "string", "contentEncoding": "base64"}
	case reflect.TypeFor[Item]():
		return map[string]any{"$ref": "#/$defs/Item"}
	}
	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int64:
		return map[string]any{"type": "integer"}
	case reflect.Uint64:
		return map[string]any{"type": "integer", "minimum": 0}
	case reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Pointer:
		return g.of(t.Elem())
	case reflect.Slice:
		return map[string]any{"type": "array", "items": g.of(t.Elem())}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": g.of(t.Elem())}
	case reflect.Struct:
		if _, done := g.defs[t.Name()]; !done {
			g.defs[t.Name()] = nil // a type that contains itself stops here
			g.defs[t.Name()] = g.object(t)
		}
		return map[string]any{"$ref": "#/$defs/" + t.Name()}
	}
	panic(fmt.Sprintf("event: no schema for %s", t))
}

// object describes a struct. There is no additionalProperties, because an
// unknown field is skipped rather than refused.
func (g *schemaGen) object(t reflect.Type) map[string]any {
	properties := map[string]any{}
	required := []string{}
	for _, f := range fieldsOf(t) {
		s := g.of(f.typ)
		if !f.required || f.typ.Kind() == reflect.Slice || f.typ.Kind() == reflect.Pointer {
			s = nullable(s, f.typ)
		}
		properties[f.name] = s
		if f.required {
			required = append(required, f.name)
		}
	}
	return map[string]any{"type": "object", "properties": properties, "required": required}
}

// nullable allows null where the decoder does: on any optional field, as a
// client may write "taskId": null, and on a required slice or pointer, as a nil
// one encodes that way.
func nullable(s map[string]any, t reflect.Type) map[string]any {
	if t == reflect.TypeFor[json.RawMessage]() {
		return s // already anything
	}
	return map[string]any{"anyOf": []any{s, map[string]any{"type": "null"}}}
}
