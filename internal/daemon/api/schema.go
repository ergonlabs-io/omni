package api

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
)

//go:generate go test -run TestSchemaFileIsCurrent -update .

const jsonSchemaDialect = "https://json-schema.org/draft/2020-12/schema"

// notificationTypes are the messages the daemon sends unasked.
var notificationTypes = map[string]reflect.Type{
	NotifyRosterEscalations: reflect.TypeFor[WatchEscalationsParams](),
	NotifyEntry:             reflect.TypeFor[EntryParams](),
	NotifyDelta:             reflect.TypeFor[DeltaParams](),
	NotifyGap:               reflect.TypeFor[GapParams](),

	NotifyUnfollowed: reflect.TypeFor[UnfollowedParams](),

	NotifyMemoryChanged: reflect.TypeFor[MemoryChangedParams](),

	NotifyRosterSession: reflect.TypeFor[WatchSessionParams](),
	NotifyRosterRemoved: reflect.TypeFor[WatchRemovedParams](),
	NotifyRosterResync:  reflect.TypeFor[WatchResyncParams](),

	NotifyRemoteClosed: reflect.TypeFor[RemoteClosedParams](),
}

// Schema returns the JSON Schema of the protocol, for clients that generate
// bindings from it. It is built by reflection from the very types the methods
// use, and a test keeps the checked-in schema.json current.
func Schema() ([]byte, error) {
	b := event.NewSchemaBuilder()
	methods := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(methodTable)) {
		m := methodTable[name]
		entry := map[string]any{"params": b.Of(m.params), "result": b.Of(m.result)}
		if m.grant != "" {
			entry["x-grant"] = m.grant
		}
		// Only experimental is said: a method the schema doesn't mark is stable.
		if stability(name) == StabilityExperimental {
			entry["x-stability"] = StabilityExperimental
		}
		methods[name] = entry
	}
	notifications := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(notificationTypes)) {
		entry := map[string]any{"params": b.Of(notificationTypes[name])}
		if experimentalNotifications[name] {
			entry["x-stability"] = StabilityExperimental
		}
		notifications[name] = entry
	}
	errorData := b.Of(reflect.TypeFor[ErrorData]())
	return json.MarshalIndent(map[string]any{
		"$schema":            jsonSchemaDialect,
		"title":              "omni client protocol",
		"x-protocol-version": ProtocolVersion,
		"x-oldest-protocol":  OldestProtocol,
		"x-item-version":     event.Version,
		"x-error-data":       errorData,
		"x-methods":          methods,
		"x-notifications":    notifications,
		"$defs":              b.Defs(),
	}, "", "  ")
}
