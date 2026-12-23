package ipc

import "encoding/json"

// JSON-RPC 2.0 error codes.
const (
	CodeParse          = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternal       = -32603
)

const jsonRPCVersion = "2.0"

// Request is an incoming call or notification from the host.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// IsNotification: a request without id requires no reply. Answering a
// notification is a protocol error on our side, not harmless redundancy.
func (r Request) IsNotification() bool { return len(r.ID) == 0 }

// Error is a JSON-RPC error object.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// Response is a reply to a request. Exactly one of the Result and Error
// fields reaches the output; the presence of Error decides which.
type Response struct {
	// ID is kept byte for byte: JSON-RPC allows both a number and a string,
	// and swapping the type would break the host's response-to-request
	// matching.
	ID     json.RawMessage
	Result any
	Error  *Error
}

// MarshalJSON writes the response by hand rather than through struct tags,
// because of one case: `result: null` is a legitimate success reply (this is
// how session.updateState answers, for example), while `omitempty` would drop
// the key entirely and turn success into a reply without a result. The split
// into two forms makes this explicit.
func (r Response) MarshalJSON() ([]byte, error) {
	id := r.ID
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	if r.Error != nil {
		return json.Marshal(struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Error   *Error          `json:"error"`
		}{jsonRPCVersion, id, r.Error})
	}
	return json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  any             `json:"result"`
	}{jsonRPCVersion, id, r.Result})
}

func NewResult(id json.RawMessage, result any) Response {
	return Response{ID: id, Result: result}
}

func NewError(id json.RawMessage, code int, msg string) Response {
	return Response{ID: id, Error: &Error{Code: code, Message: msg}}
}
