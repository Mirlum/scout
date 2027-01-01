package contract

// HTTP method constants per route for wire version 1. The method is part of
// the signed request canonical string (RequestSigningInput.Method), so a
// wrong method is a protocol error: these constants are normative contract
// data and must be used by both the node and the central (never hardcoded
// literals). The contracttest suite enforces the operation table below.
const (
	MethodEnroll      = "POST"
	MethodHeartbeat   = "POST"
	MethodOutboxPush  = "POST"
	MethodTaskPoll    = "POST"
	MethodTaskResult  = "PUT"
	MethodKeyRotation = "POST"
)

// Operation names of the normative route table.
const (
	OperationEnroll      = "enroll"
	OperationHeartbeat   = "heartbeat"
	OperationOutboxPush  = "outbox_push"
	OperationTaskPoll    = "task_poll"
	OperationTaskResult  = "task_result"
	OperationKeyRotation = "key_rotation"
)

// Path templates (parameters in braces) of the normative route table.
const (
	PathTemplateEnroll      = "/v1/enroll"
	PathTemplateHeartbeat   = "/v1/nodes/{node_id}/heartbeat"
	PathTemplateOutboxPush  = "/v1/nodes/{node_id}/outbox"
	PathTemplateTaskPoll    = "/v1/nodes/{node_id}/tasks/poll"
	PathTemplateTaskResult  = "/v1/nodes/{node_id}/tasks/{task_id}/result"
	PathTemplateKeyRotation = "/v1/nodes/{node_id}/key-rotation"
)

// Operation is one method+path-template pair of the wire contract.
type Operation struct {
	Name   string `json:"name"`
	Method string `json:"method"`
	Path   string `json:"path"`
}

var operations = []Operation{
	{Name: OperationEnroll, Method: MethodEnroll, Path: PathTemplateEnroll},
	{Name: OperationHeartbeat, Method: MethodHeartbeat, Path: PathTemplateHeartbeat},
	{Name: OperationOutboxPush, Method: MethodOutboxPush, Path: PathTemplateOutboxPush},
	{Name: OperationTaskPoll, Method: MethodTaskPoll, Path: PathTemplateTaskPoll},
	{Name: OperationTaskResult, Method: MethodTaskResult, Path: PathTemplateTaskResult},
	{Name: OperationKeyRotation, Method: MethodKeyRotation, Path: PathTemplateKeyRotation},
}

// Operations returns the normative operation table (name, method and path
// template) of wire version 1. It returns a copy; callers cannot mutate the
// canonical table.
func Operations() []Operation {
	out := make([]Operation, len(operations))
	copy(out, operations)
	return out
}

// OperationFor returns the operation with the given name.
func OperationFor(name string) (Operation, bool) {
	for _, op := range operations {
		if op.Name == name {
			return op, true
		}
	}
	return Operation{}, false
}
