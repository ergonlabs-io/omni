package benchharness

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// openAIReq is the part of a Chat Completions request the script reads.
type openAIReq struct {
	Messages []struct {
		Role string `json:"role"`
	} `json:"messages"`
	Stream        bool `json:"stream"`
	StreamOptions struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}

// serveOpenAI answers a Chat Completions request. A bash step is a call to a tool
// named "bash" taking {"command": ...}, which is the name and argument opencode's
// own shell tool has. Escalation is omni's and means nothing to another harness,
// so it is dropped. Usage comes with the reply as OpenAI sends it: always when
// not streaming, and when the request asks for it when streaming.
func (s *Scripted) serveOpenAI(w http.ResponseWriter, body []byte) {
	if s.limited.Add(1) <= int64(s.RateLimits) {
		w.Header().Set("Retry-After", fmt.Sprint(s.RetryAfter))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"scripted limit","type":"rate_limit_exceeded","code":"rate_limit_exceeded"}}`)
		return
	}
	var req openAIReq
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	turn := 0
	for _, m := range req.Messages {
		if m.Role == "assistant" {
			turn++
		}
	}
	step := Step{Text: "Done."}
	if turn < len(s.Steps) {
		step = s.Steps[turn]
	}
	s.replyOpenAI(w, req, turn, len(body)/4, step)
}

type jsonObj = map[string]any

func (s *Scripted) replyOpenAI(w http.ResponseWriter, req openAIReq, turn, input int, step Step) {
	id := fmt.Sprintf("chatcmpl-scripted-%d", turn)
	cached := 0
	if turn > 0 {
		cached = input / 2
	}
	var message jsonObj
	var output int
	finish := "stop"
	if step.Bash != "" {
		args, _ := json.Marshal(jsonObj{"command": step.Bash, "description": "scripted run"})
		output = len(args) / 4
		finish = "tool_calls"
		message = jsonObj{"role": "assistant", "content": nil, "tool_calls": []any{jsonObj{
			"id": fmt.Sprintf("call_scripted_%d", turn), "type": "function",
			"function": jsonObj{"name": "bash", "arguments": string(args)}}}}
	} else {
		output = len(step.Text)/4 + 1
		message = jsonObj{"role": "assistant", "content": step.Text}
	}
	usage := jsonObj{"prompt_tokens": input, "completion_tokens": output, "total_tokens": input + output,
		"prompt_tokens_details": jsonObj{"cached_tokens": cached}}

	if !req.Stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jsonObj{"id": id, "object": "chat.completion", "model": s.Model,
			"choices": []any{jsonObj{"index": 0, "message": message, "finish_reason": finish}}, "usage": usage})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	chunk := func(delta jsonObj, finishReason any, extra jsonObj) {
		c := jsonObj{"id": id, "object": "chat.completion.chunk", "model": s.Model,
			"choices": []any{jsonObj{"index": 0, "delta": delta, "finish_reason": finishReason}}}
		for k, v := range extra {
			c[k] = v
		}
		b, _ := json.Marshal(c)
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	chunk(jsonObj{"role": "assistant", "content": ""}, nil, nil)
	if calls, ok := message["tool_calls"].([]any); ok {
		call := calls[0].(jsonObj)
		fn := call["function"].(jsonObj)
		// The name and id come first and the arguments after, in two pieces, as a
		// real stream splits them: a client has to join them.
		args := fn["arguments"].(string)
		cut := len(args) / 2
		chunk(jsonObj{"tool_calls": []any{jsonObj{"index": 0, "id": call["id"], "type": "function",
			"function": jsonObj{"name": "bash", "arguments": args[:cut]}}}}, nil, nil)
		chunk(jsonObj{"tool_calls": []any{jsonObj{"index": 0, "function": jsonObj{"arguments": args[cut:]}}}}, nil, nil)
	} else {
		chunk(jsonObj{"content": step.Text}, nil, nil)
	}
	chunk(jsonObj{}, finish, nil)
	if req.StreamOptions.IncludeUsage {
		b, _ := json.Marshal(jsonObj{"id": id, "object": "chat.completion.chunk", "model": s.Model, "choices": []any{}, "usage": usage})
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}
