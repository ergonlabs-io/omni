package config

import (
	"maps"
	"slices"

	"github.com/BurntSushi/toml"
)

// loadGlobal reads and validates ~/.omni/omni.conf. A missing file is not
// an error — callers check os.IsNotExist and treat the layer as absent.
func loadGlobal(path string) (rawGlobal, *fileLoad, error) {
	fl, err := readFile(path)
	if err != nil {
		return rawGlobal{}, nil, err
	}
	var g rawGlobal
	if _, err := toml.Decode(fl.content, &g); err != nil {
		return rawGlobal{}, fl, err
	}
	generic, err := decodeGeneric(fl)
	if err != nil {
		return rawGlobal{}, fl, err
	}
	fl.issues = append(fl.issues, checkGlobalKeys(generic, fl)...)
	return g, fl, nil
}

// checkGlobalKeys validates every key present in omni.conf: top level must
// be "defaults", "agents", "backends", "native", "models", "sandbox", "mcp", "budget", "sessions", "audit" or "relay"; under [defaults], keys must be in
// knownDefaultsPaths; under [agents.<name>], keys must be in
// knownAgentPaths (agent names themselves are user-chosen and unrestricted
// here — profiles.d can register arbitrary agents); under
// [backends.<name>], keys must be in knownBackendPaths; under [models.<glob>],
// keys must be in knownModelPaths; under [mcp.<id>], keys must be in knownMCPPaths.
func checkGlobalKeys(generic map[string]interface{}, fl *fileLoad) []Issue {
	var issues []Issue
	for _, topKey := range slices.Sorted(maps.Keys(generic)) {
		topVal := generic[topKey]
		switch topKey {
		case "defaults":
			sub, ok := topVal.(map[string]interface{})
			if !ok {
				continue
			}
			leaves := map[string]interface{}{}
			flattenLeaves("", sub, leaves)
			for _, p := range sortedLeaves(leaves) {
				if !knownPath(p, knownDefaultsPaths, nil) {
					full := "defaults." + p
					issues = append(issues, unknownKeyIssue(full, p, fl.src(full), knownDefaultsPaths))
				}
			}
		case "agents":
			agentsMap, ok := topVal.(map[string]interface{})
			if !ok {
				continue
			}
			for _, agentName := range slices.Sorted(maps.Keys(agentsMap)) {
				agentVal := agentsMap[agentName]
				sub, ok := agentVal.(map[string]interface{})
				if !ok {
					continue
				}
				leaves := map[string]interface{}{}
				flattenLeaves("", sub, leaves)
				for _, p := range sortedLeaves(leaves) {
					v := leaves[p]
					full := "agents." + agentName + "." + p
					if p == "route" {
						issues = append(issues, checkRouteKeys(v, full, fl.src(full))...)
						continue
					}
					if !knownPath(p, knownAgentPaths, knownAgentWildcards) {
						issues = append(issues, unknownKeyIssue(full, p, fl.src(full), knownAgentPaths))
					}
				}
			}
		case "backends":
			backendsMap, ok := topVal.(map[string]interface{})
			if !ok {
				continue
			}
			for _, backendName := range slices.Sorted(maps.Keys(backendsMap)) {
				backendVal := backendsMap[backendName]
				sub, ok := backendVal.(map[string]interface{})
				if !ok {
					continue
				}
				// A glob can hold dots, so the per-model tables are read by their own
				// keys and not as dotted paths.
				perModel, _ := sub["models"].(map[string]interface{})
				rest := maps.Clone(sub)
				delete(rest, "models")
				leaves := map[string]interface{}{}
				flattenLeaves("", rest, leaves)
				for _, p := range sortedLeaves(leaves) {
					if !knownPath(p, knownBackendPaths, knownBackendWildcards) {
						full := "backends." + backendName + "." + p
						issues = append(issues, unknownKeyIssue(full, p, fl.src(full), knownBackendPaths))
					}
				}
				for _, pattern := range slices.Sorted(maps.Keys(perModel)) {
					full := "backends." + backendName + ".models." + pattern
					table, ok := perModel[pattern].(map[string]interface{})
					if !ok {
						continue
					}
					for _, key := range slices.Sorted(maps.Keys(table)) {
						if !knownBackendModelPaths[key] {
							issues = append(issues, unknownKeyIssue(full+"."+key, key, fl.src(full+"."+key), knownBackendModelPaths))
						}
					}
				}
			}
		case "native":
			sub, ok := topVal.(map[string]interface{})
			if !ok {
				continue
			}
			leaves := map[string]interface{}{}
			flattenLeaves("", sub, leaves)
			for _, p := range sortedLeaves(leaves) {
				if !knownPath(p, knownNativePaths, knownNativeWildcards) {
					full := "native." + p
					issues = append(issues, unknownKeyIssue(full, p, fl.src(full), knownNativePaths))
				}
			}
		case "models":
			modelsMap, ok := topVal.(map[string]interface{})
			if !ok {
				continue
			}
			for _, pattern := range slices.Sorted(maps.Keys(modelsMap)) {
				sub, ok := modelsMap[pattern].(map[string]interface{})
				if !ok {
					continue
				}
				full := "models." + pattern
				leaves := map[string]interface{}{}
				flattenLeaves("", sub, leaves)
				for _, p := range sortedLeaves(leaves) {
					if !knownModelPaths[p] {
						issues = append(issues, unknownKeyIssue(full+"."+p, p, fl.src(full+"."+p), knownModelPaths))
					}
				}
			}
		case "sandbox":
			sub, ok := topVal.(map[string]interface{})
			if !ok {
				continue
			}
			leaves := map[string]interface{}{}
			flattenLeaves("", sub, leaves)
			for _, p := range sortedLeaves(leaves) {
				if !knownPath(p, knownSandboxPaths, knownSandboxWildcards) {
					full := "sandbox." + p
					issues = append(issues, unknownKeyIssue(full, p, fl.src(full), knownSandboxPaths))
				}
			}
		case "mcp":
			servers, ok := topVal.(map[string]interface{})
			if !ok {
				continue
			}
			for _, id := range slices.Sorted(maps.Keys(servers)) {
				sub, ok := servers[id].(map[string]interface{})
				// applyMCP refuses a table named like a credential, without repeating it.
				if !ok || looksLikeCredential(id) {
					continue
				}
				full := "mcp." + id
				leaves := map[string]interface{}{}
				flattenLeaves("", sub, leaves)
				for _, p := range sortedLeaves(leaves) {
					if !knownMCPPaths[p] {
						issues = append(issues, unknownKeyIssue(full+"."+p, p, fl.src(full+"."+p), knownMCPPaths))
					}
				}
			}
		case "budget":
			sub, ok := topVal.(map[string]interface{})
			if !ok {
				continue
			}
			leaves := map[string]interface{}{}
			flattenLeaves("", sub, leaves)
			for _, p := range sortedLeaves(leaves) {
				if !knownBudgetPaths[p] {
					full := "budget." + p
					issues = append(issues, unknownKeyIssue(full, p, fl.src(full), knownBudgetPaths))
				}
			}
		case "sessions":
			sub, ok := topVal.(map[string]interface{})
			if !ok {
				continue
			}
			leaves := map[string]interface{}{}
			flattenLeaves("", sub, leaves)
			for _, p := range sortedLeaves(leaves) {
				if !knownSessionsPaths[p] {
					full := "sessions." + p
					issues = append(issues, unknownKeyIssue(full, p, fl.src(full), knownSessionsPaths))
				}
			}
		case "audit":
			sub, ok := topVal.(map[string]interface{})
			if !ok {
				continue
			}
			leaves := map[string]interface{}{}
			flattenLeaves("", sub, leaves)
			for _, p := range sortedLeaves(leaves) {
				if !knownAuditPaths[p] {
					full := "audit." + p
					issues = append(issues, unknownKeyIssue(full, p, fl.src(full), knownAuditPaths))
				}
			}
		case "relay":
			sub, ok := topVal.(map[string]interface{})
			if !ok {
				continue
			}
			leaves := map[string]interface{}{}
			flattenLeaves("", sub, leaves)
			for _, p := range sortedLeaves(leaves) {
				if !knownRelayPaths[p] {
					full := "relay." + p
					issues = append(issues, unknownKeyIssue(full, p, fl.src(full), knownRelayPaths))
				}
			}
		default:
			issues = append(issues, unknownKeyIssue(topKey, topKey, fl.src(topKey),
				map[string]bool{"defaults": true, "agents": true, "backends": true, "native": true, "models": true, "sandbox": true, "mcp": true, "budget": true, "sessions": true, "audit": true, "relay": true}))
		}
	}
	return issues
}
