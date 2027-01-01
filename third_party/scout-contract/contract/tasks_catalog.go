package contract

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"
)

// Task type names of wire version 1. New task types always enter through the
// catalog (and are negotiated through heartbeat capabilities).
const (
	TaskReconcileNow = "observer.reconcile_now"
	TaskConfigPatch  = "observer.config.patch"
)

// taskVersions maps each catalog task type to its supported versions.
var taskVersions = map[string][]int{
	TaskReconcileNow: {1},
	TaskConfigPatch:  {1},
}

// Catalog returns the task types and versions of wire version 1.
func Catalog() []TaskCapability {
	return []TaskCapability{
		{Type: TaskReconcileNow, Version: 1},
		{Type: TaskConfigPatch, Version: 1},
	}
}

func catalogTask(taskType string) ([]int, bool) {
	vs, ok := taskVersions[taskType]
	return vs, ok
}

// CatalogSupports reports whether taskType at version is in the catalog.
func CatalogSupports(taskType string, version int) bool {
	vs, ok := taskVersions[taskType]
	if !ok {
		return false
	}
	for _, v := range vs {
		if v == version {
			return true
		}
	}
	return false
}

// ReconcileNowResult is the data of a succeeded observer.reconcile_now task.
// Coalesced is true when this task shared the reconciliation that satisfied
// other pending requests instead of causing a distinct one.
type ReconcileNowResult struct {
	Coalesced bool `json:"coalesced"`
}

// ConfigPatchResult is the data of a succeeded observer.config.patch task.
type ConfigPatchResult struct {
	Revision uint64 `json:"revision"`
}

// ConfigPatchArgs is the argument object of observer.config.patch v1.
type ConfigPatchArgs struct {
	IfRevision *uint64                    `json:"if_revision,omitempty"`
	Patch      map[string]json.RawMessage `json:"patch"`
}

// ConfigValueKind is the JSON value kind accepted for a config key.
type ConfigValueKind string

const (
	ConfigKindDuration ConfigValueKind = "duration"
	ConfigKindInt      ConfigValueKind = "int"
	ConfigKindNumber   ConfigValueKind = "number"
)

// ConfigKeySpec describes one whitelisted key of observer.config.patch v1.
type ConfigKeySpec struct {
	Key       string
	Kind      ConfigValueKind
	MinMS     int64
	MaxMS     int64
	MinInt    int64
	MaxInt    int64
	MinNumber float64
	MaxNumber float64
}

// ConfigPatchWhitelist is the closed list of keys observer.config.patch v1
// may change. Adding keys or changing types/ranges requires
// observer.config.patch version 2.
var ConfigPatchWhitelist = []ConfigKeySpec{
	{Key: "thresholds.active_after", Kind: ConfigKindDuration, MinMS: 1_000, MaxMS: 24 * 60 * 60 * 1000},
	{Key: "thresholds.stale_after", Kind: ConfigKindDuration, MinMS: 1_000, MaxMS: 7 * 24 * 60 * 60 * 1000},
	{Key: "thresholds.tokens_warn", Kind: ConfigKindInt, MinInt: 0, MaxInt: 1_000_000_000_000_000},
	{Key: "thresholds.tokens_critical", Kind: ConfigKindInt, MinInt: 0, MaxInt: 1_000_000_000_000_000},
	{Key: "thresholds.cost_warn_usd", Kind: ConfigKindNumber, MinNumber: 0, MaxNumber: 1_000_000_000},
	{Key: "thresholds.cost_critical_usd", Kind: ConfigKindNumber, MinNumber: 0, MaxNumber: 1_000_000_000},
	{Key: "watcher.reconcile_interval", Kind: ConfigKindDuration, MinMS: 1_000, MaxMS: 60 * 60 * 1000},
	{Key: "watcher.debounce", Kind: ConfigKindDuration, MinMS: 0, MaxMS: 10_000},
}

// ConfigKeySpecFor returns the whitelist entry for key.
func ConfigKeySpecFor(key string) (ConfigKeySpec, bool) {
	for _, s := range ConfigPatchWhitelist {
		if s.Key == key {
			return s, true
		}
	}
	return ConfigKeySpec{}, false
}

// ValidateTaskArgs validates the raw argument object of a catalog task against
// the contract. For observer.config.patch this static validation includes the
// closed whitelist, value types/ranges, duplicate keys and the cross-field
// rule between active_after and stale_after when both keys are in the patch.
// It cannot see the node's current configuration: the node MUST additionally
// validate the resulting full configuration (including cross-field rules with
// keys not present in the patch) and reject the task with task_args_invalid,
// without partial effect, if the result would be invalid.
func ValidateTaskArgs(taskType string, version int, raw json.RawMessage) error {
	if !CatalogSupports(taskType, version) {
		if _, ok := catalogTask(taskType); !ok {
			return invalid(CodeTaskUnknownType, "type", "unknown task type %q", taskType)
		}
		return invalid(CodeTaskUnsupportedVersion, "version", "unsupported version %d for %s", version, taskType)
	}
	switch taskType {
	case TaskReconcileNow:
		return validateReconcileNowArgs(raw)
	case TaskConfigPatch:
		return validateConfigPatchArgs(raw)
	default:
		return invalid(CodeTaskUnknownType, "type", "unknown task type %q", taskType)
	}
}

func validateReconcileNowArgs(raw json.RawMessage) error {
	m, err := decodeStrictObject(raw)
	if err != nil {
		return invalid(CodeTaskArgsInvalid, "args", "%v", err)
	}
	if len(m) != 0 {
		for k := range m {
			return invalid(CodeTaskArgsInvalid, "args."+k, "unknown field")
		}
	}
	return nil
}

func validateConfigPatchArgs(raw json.RawMessage) error {
	m, err := decodeStrictObject(raw)
	if err != nil {
		return invalid(CodeTaskArgsInvalid, "args", "%v", err)
	}
	// Only if_revision and patch are allowed at the top level.
	for k := range m {
		if k != "if_revision" && k != "patch" {
			return invalid(CodeTaskArgsInvalid, "args."+k, "unknown field")
		}
	}
	patchRaw, ok := m["patch"]
	if !ok {
		return invalid(CodeTaskArgsInvalid, "args.patch", "is required")
	}
	pm, err := decodeStrictObject(patchRaw)
	if err != nil {
		return invalid(CodeTaskArgsInvalid, "args.patch", "%v", err)
	}
	if len(pm) == 0 {
		return invalid(CodeTaskArgsInvalid, "args.patch", "must change at least one key")
	}
	if revRaw, ok := m["if_revision"]; ok {
		if !isJSONUnsignedInteger(revRaw) {
			return invalid(CodeTaskArgsInvalid, "args.if_revision", "must be an unsigned integer")
		}
	}
	durations := make(map[string]int64, 2)
	for key, val := range pm {
		spec, ok := ConfigKeySpecFor(key)
		if !ok {
			return invalid(CodeTaskArgsInvalid, "args.patch."+key, "key is not in the whitelist")
		}
		switch spec.Kind {
		case ConfigKindDuration:
			ms, err := parseDurationValue(val)
			if err != nil {
				return invalid(CodeTaskArgsInvalid, "args.patch."+key, "%v", err)
			}
			if ms < spec.MinMS || ms > spec.MaxMS {
				return invalid(CodeTaskArgsInvalid, "args.patch."+key, "duration out of range [%dms,%dms]", spec.MinMS, spec.MaxMS)
			}
			durations[key] = ms
		case ConfigKindInt:
			n, err := parseIntValue(val)
			if err != nil {
				return invalid(CodeTaskArgsInvalid, "args.patch."+key, "%v", err)
			}
			if n < spec.MinInt || n > spec.MaxInt {
				return invalid(CodeTaskArgsInvalid, "args.patch."+key, "integer out of range [%d,%d]", spec.MinInt, spec.MaxInt)
			}
		case ConfigKindNumber:
			f, err := parseNumberValue(val)
			if err != nil {
				return invalid(CodeTaskArgsInvalid, "args.patch."+key, "%v", err)
			}
			if f < spec.MinNumber || f > spec.MaxNumber {
				return invalid(CodeTaskArgsInvalid, "args.patch."+key, "number out of range [%v,%v]", spec.MinNumber, spec.MaxNumber)
			}
		}
	}
	if active, ok := durations["thresholds.active_after"]; ok {
		if stale, ok := durations["thresholds.stale_after"]; ok && active >= stale {
			return invalid(CodeTaskArgsInvalid, "args.patch", "thresholds.active_after must be less than thresholds.stale_after")
		}
	}
	return nil
}

// decodeStrictObject decodes raw as a JSON object, rejecting non-objects,
// duplicate keys and trailing data. Unknown fields are checked by callers.
func decodeStrictObject(raw []byte) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := DecodeStrict(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

type catalogError string

func (e catalogError) Error() string { return string(e) }

func isJSONUnsignedInteger(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil
}

func parseIntValue(raw json.RawMessage) (int64, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s[0] == '"' || s == "true" || s == "false" || s == "null" {
		return 0, catalogError("must be an integer")
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, catalogError("must be an integer")
	}
	return n, nil
}

func parseNumberValue(raw json.RawMessage) (float64, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s[0] == '"' || s == "true" || s == "false" || s == "null" {
		return 0, catalogError("must be a number")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, catalogError("must be a finite number")
	}
	return f, nil
}

func parseDurationValue(raw json.RawMessage) (int64, error) {
	var str string
	if err := json.Unmarshal(raw, &str); err != nil {
		return 0, catalogError("must be a Go duration string")
	}
	d, err := time.ParseDuration(str)
	if err != nil {
		return 0, catalogError("must be a Go duration string")
	}
	return d.Milliseconds(), nil
}

func validateResultData(taskType string, version int, raw json.RawMessage) error {
	m, err := decodeStrictObject(raw)
	if err != nil {
		return invalid(CodeBadRequest, "data", "%v", err)
	}
	switch taskType {
	case TaskReconcileNow:
		if len(m) != 1 {
			return invalid(CodeBadRequest, "data", "must be exactly {\"coalesced\":bool}")
		}
		v, ok := m["coalesced"]
		if !ok {
			return invalid(CodeBadRequest, "data", "must be exactly {\"coalesced\":bool}")
		}
		var b bool
		if err := json.Unmarshal(v, &b); err != nil {
			return invalid(CodeBadRequest, "data.coalesced", "must be a boolean")
		}
		return nil
	case TaskConfigPatch:
		if len(m) != 1 {
			return invalid(CodeBadRequest, "data", "must be exactly {\"revision\":uint}")
		}
		v, ok := m["revision"]
		if !ok || !isJSONUnsignedInteger(v) {
			return invalid(CodeBadRequest, "data.revision", "must be an unsigned integer")
		}
		rev, err := strconv.ParseUint(strings.TrimSpace(string(v)), 10, 64)
		if err != nil || rev == 0 {
			return invalid(CodeBadRequest, "data.revision", "must be > 0")
		}
		return nil
	default:
		return invalid(CodeTaskUnknownType, "type", "unknown task type %q", taskType)
	}
}
