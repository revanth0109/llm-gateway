package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	smithy "github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/revanth0109/llm-gateway/internal/llm"
)

// BedrockConfig holds the settings for an Amazon Bedrock provider. AWS
// credentials and the region come from the config and the standard AWS
// environment (env vars, shared config files, SSO or an IAM role).
type BedrockConfig struct {
	Name         string
	Region       string
	Timeout      time.Duration
	BaseEndpoint string                  // optional, for local endpoints and tests
	Credentials  aws.CredentialsProvider // optional, for tests
}

// Bedrock calls AWS models through the Bedrock Converse API. Requests and
// responses are translated to and from the OpenAI-compatible types.
type Bedrock struct {
	name   string
	client *bedrockruntime.Client
}

// NewBedrock builds a Bedrock provider. It loads the default AWS config so
// credentials resolve the same way as in the AWS CLI.
func NewBedrock(ctx context.Context, cfg BedrockConfig) (*Bedrock, error) {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 120 * time.Second
	}
	var opts []func(*awsconfig.LoadOptions) error
	if cfg.Region != "" {
		opts = append(opts, awsconfig.WithRegion(cfg.Region))
	}
	if cfg.Credentials != nil {
		opts = append(opts, awsconfig.WithCredentialsProvider(cfg.Credentials))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("bedrock %s: load AWS config: %w", cfg.Name, err)
	}
	awsCfg.HTTPClient = &http.Client{
		Timeout: cfg.Timeout,
		Transport: &http.Transport{
			MaxIdleConns:        100,
			MaxIdleConnsPerHost: 20,
			IdleConnTimeout:     90 * time.Second,
		},
	}
	client := bedrockruntime.NewFromConfig(awsCfg, func(o *bedrockruntime.Options) {
		if cfg.BaseEndpoint != "" {
			o.BaseEndpoint = aws.String(cfg.BaseEndpoint)
		}
	})
	return &Bedrock{name: cfg.Name, client: client}, nil
}

func (p *Bedrock) Do(ctx context.Context, req *llm.ChatRequest, model string) (*Result, error) {
	if req.Stream {
		return p.stream(ctx, req, model)
	}
	in, err := p.converseInput(req, model)
	if err != nil {
		return nil, &Error{Provider: p.name, Status: http.StatusBadRequest, Message: err.Error()}
	}
	out, err := p.client.Converse(ctx, in)
	if err != nil {
		return nil, p.wrapErr(err)
	}
	resp, usage, err := p.converseResult(out, model)
	if err != nil {
		return nil, &Error{Provider: p.name, Message: "decode response", Err: err}
	}
	return &Result{Response: resp, Usage: usage, Model: model, Provider: p.name}, nil
}

func (p *Bedrock) converseInput(req *llm.ChatRequest, model string) (*bedrockruntime.ConverseInput, error) {
	system, messages, err := convertMessages(req.Messages)
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		return nil, fmt.Errorf("messages need at least one user or assistant message")
	}
	in := &bedrockruntime.ConverseInput{
		ModelId:  aws.String(model),
		Messages: messages,
		System:   system,
	}
	if ic, err := convertInference(req); err != nil {
		return nil, err
	} else {
		in.InferenceConfig = ic
	}
	if tc, err := convertTools(req); err != nil {
		return nil, err
	} else {
		in.ToolConfig = tc
	}
	return in, nil
}

// openAIToolCall is the OpenAI form of a function call. The Bedrock tool use
// block maps to and from it.
type openAIToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func newOpenAIToolCall(id, name, arguments string) openAIToolCall {
	c := openAIToolCall{ID: id, Type: "function"}
	c.Function.Name = name
	c.Function.Arguments = arguments
	return c
}

func convertMessages(in []llm.Message) ([]types.SystemContentBlock, []types.Message, error) {
	var system []types.SystemContentBlock
	var out []types.Message
	add := func(role types.ConversationRole, blocks ...types.ContentBlock) {
		if len(blocks) == 0 {
			return
		}
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Content = append(out[n-1].Content, blocks...)
			return
		}
		out = append(out, types.Message{Role: role, Content: blocks})
	}

	for i, m := range in {
		text, err := messageText(m)
		if err != nil {
			return nil, nil, fmt.Errorf("message %d: %w", i, err)
		}
		switch strings.ToLower(m.Role) {
		case "system", "developer":
			if text != "" {
				system = append(system, &types.SystemContentBlockMemberText{Value: text})
			}
		case "user":
			if text == "" {
				return nil, nil, fmt.Errorf("message %d: user message has no text", i)
			}
			add(types.ConversationRoleUser, &types.ContentBlockMemberText{Value: text})
		case "assistant":
			var blocks []types.ContentBlock
			if text != "" {
				blocks = append(blocks, &types.ContentBlockMemberText{Value: text})
			}
			calls, err := parseToolCalls(m.ToolCalls)
			if err != nil {
				return nil, nil, fmt.Errorf("message %d: %w", i, err)
			}
			for _, c := range calls {
				blocks = append(blocks, &types.ContentBlockMemberToolUse{Value: c})
			}
			if len(blocks) == 0 {
				return nil, nil, fmt.Errorf("message %d: assistant message is empty", i)
			}
			add(types.ConversationRoleAssistant, blocks...)
		case "tool", "function":
			if m.ToolCallID == "" {
				return nil, nil, fmt.Errorf("message %d: tool message needs tool_call_id", i)
			}
			content := text
			if content == "" {
				content = "(no output)"
			}
			add(types.ConversationRoleUser, &types.ContentBlockMemberToolResult{Value: types.ToolResultBlock{
				ToolUseId: aws.String(m.ToolCallID),
				Content:   []types.ToolResultContentBlock{&types.ToolResultContentBlockMemberText{Value: content}},
			}})
		default:
			return nil, nil, fmt.Errorf("message %d: role %q is not supported by the Bedrock provider", i, m.Role)
		}
	}
	return system, out, nil
}

// messageText reads a text content string, or content parts that hold text.
// Other part types (images, audio) are rejected.
func messageText(m llm.Message) (string, error) {
	if len(m.Content) == 0 {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(m.Content, &s); err == nil {
		return s, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(m.Content, &parts); err != nil {
		return "", fmt.Errorf("content must be a string or a list of text parts")
	}
	var b strings.Builder
	for _, p := range parts {
		switch p.Type {
		case "text", "input_text", "":
			b.WriteString(p.Text)
		default:
			return "", fmt.Errorf("the Bedrock provider supports text content only (got %q)", p.Type)
		}
	}
	return b.String(), nil
}

func parseToolCalls(raw json.RawMessage) ([]types.ToolUseBlock, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var calls []openAIToolCall
	if err := json.Unmarshal(raw, &calls); err != nil {
		return nil, fmt.Errorf("invalid tool_calls: %v", err)
	}
	out := make([]types.ToolUseBlock, 0, len(calls))
	for _, c := range calls {
		name := c.Function.Name
		if name == "" {
			return nil, fmt.Errorf("tool call needs a function name")
		}
		id := c.ID
		if id == "" {
			id = "call_" + name
		}
		input := map[string]any{}
		if args := strings.TrimSpace(c.Function.Arguments); args != "" {
			if err := json.Unmarshal([]byte(args), &input); err != nil {
				return nil, fmt.Errorf("tool call %q has invalid arguments: %v", name, err)
			}
		}
		out = append(out, types.ToolUseBlock{
			ToolUseId: aws.String(id),
			Name:      aws.String(name),
			Input:     document.NewLazyDocument(input),
		})
	}
	return out, nil
}

func convertInference(req *llm.ChatRequest) (*types.InferenceConfiguration, error) {
	cfg := &types.InferenceConfiguration{}
	used := false
	if n := req.MaxOutputTokens(); n > 0 {
		cfg.MaxTokens = aws.Int32(int32(n))
		used = true
	}
	if req.Temperature != nil {
		cfg.Temperature = aws.Float32(float32(*req.Temperature))
		used = true
	}
	if req.TopP != nil {
		cfg.TopP = aws.Float32(float32(*req.TopP))
		used = true
	}
	if len(req.Stop) > 0 {
		var stops []string
		if err := json.Unmarshal(req.Stop, &stops); err != nil {
			var one string
			if err := json.Unmarshal(req.Stop, &one); err != nil {
				return nil, fmt.Errorf("stop must be a string or a list of strings")
			}
			if one != "" {
				stops = []string{one}
			}
		}
		if len(stops) > 0 {
			cfg.StopSequences = stops
			used = true
		}
	}
	if !used {
		return nil, nil
	}
	return cfg, nil
}

func convertTools(req *llm.ChatRequest) (*types.ToolConfiguration, error) {
	if len(req.Tools) == 0 {
		return nil, nil
	}
	var tools []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"function"`
	}
	if err := json.Unmarshal(req.Tools, &tools); err != nil {
		return nil, fmt.Errorf("invalid tools: %v", err)
	}
	disable, err := toolChoiceDisabled(req.ToolChoice)
	if err != nil {
		return nil, err
	}
	if disable {
		return nil, nil
	}
	cfg := &types.ToolConfiguration{}
	for _, t := range tools {
		if t.Type != "" && t.Type != "function" {
			return nil, fmt.Errorf("tool type %q is not supported by the Bedrock provider", t.Type)
		}
		name := t.Function.Name
		if name == "" {
			return nil, fmt.Errorf("tool needs a function name")
		}
		params := map[string]any{"type": "object", "properties": map[string]any{}}
		if len(t.Function.Parameters) > 0 && string(t.Function.Parameters) != "null" {
			var raw any
			if err := json.Unmarshal(t.Function.Parameters, &raw); err != nil {
				return nil, fmt.Errorf("tool %q has invalid parameters: %v", name, err)
			}
			if m, ok := raw.(map[string]any); ok {
				params = m
			}
		}
		spec := types.ToolSpecification{
			Name:        aws.String(name),
			InputSchema: &types.ToolInputSchemaMemberJson{Value: document.NewLazyDocument(params)},
		}
		if t.Function.Description != "" {
			spec.Description = aws.String(t.Function.Description)
		}
		cfg.Tools = append(cfg.Tools, &types.ToolMemberToolSpec{Value: spec})
	}
	if len(cfg.Tools) == 0 {
		return nil, nil
	}
	choice, err := convertToolChoice(req.ToolChoice)
	if err != nil {
		return nil, err
	}
	cfg.ToolChoice = choice
	return cfg, nil
}

// toolChoiceDisabled reports whether the request asks for no tool calls. The
// Converse API has no "none" choice, so the tools are left out instead.
func toolChoiceDisabled(raw json.RawMessage) (bool, error) {
	if len(raw) == 0 {
		return false, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.EqualFold(s, "none"), nil
	}
	return false, nil
}

func convertToolChoice(raw json.RawMessage) (types.ToolChoice, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch strings.ToLower(s) {
		case "", "auto":
			return &types.ToolChoiceMemberAuto{}, nil
		case "required", "any":
			return &types.ToolChoiceMemberAny{}, nil
		case "none":
			return nil, nil
		default:
			return nil, fmt.Errorf("tool_choice %q is not supported by the Bedrock provider", s)
		}
	}
	var named struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &named); err != nil || named.Function.Name == "" {
		return nil, fmt.Errorf("tool_choice must be auto, required, none or a named function")
	}
	return &types.ToolChoiceMemberTool{Value: types.SpecificToolChoice{Name: aws.String(named.Function.Name)}}, nil
}

func (p *Bedrock) converseResult(out *bedrockruntime.ConverseOutput, model string) (*llm.ChatResponse, *llm.Usage, error) {
	msgOut, ok := out.Output.(*types.ConverseOutputMemberMessage)
	if !ok {
		return nil, nil, fmt.Errorf("unexpected response output %T", out.Output)
	}
	var text strings.Builder
	var calls []openAIToolCall
	for _, block := range msgOut.Value.Content {
		switch b := block.(type) {
		case *types.ContentBlockMemberText:
			text.WriteString(b.Value)
		case *types.ContentBlockMemberToolUse:
			args := "{}"
			if b.Value.Input != nil {
				if raw, err := b.Value.Input.MarshalSmithyDocument(); err == nil && len(raw) > 0 {
					args = string(raw)
				}
			}
			calls = append(calls, newOpenAIToolCall(aws.ToString(b.Value.ToolUseId), aws.ToString(b.Value.Name), args))
		}
	}
	content, _ := json.Marshal(text.String())
	msg := llm.Message{Role: "assistant", Content: content}
	if len(calls) > 0 {
		if raw, err := json.Marshal(calls); err == nil {
			msg.ToolCalls = raw
		}
	}
	finish := finishReason(out.StopReason)
	usage := usageOf(out.Usage)
	resp := &llm.ChatResponse{
		ID:      fmt.Sprintf("chatcmpl-bedrock-%d", time.Now().UnixNano()),
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: []llm.Choice{{
			Index:        0,
			Message:      &msg,
			FinishReason: &finish,
		}},
		Usage: usage,
	}
	return resp, usage, nil
}

func usageOf(u *types.TokenUsage) *llm.Usage {
	if u == nil {
		return nil
	}
	out := &llm.Usage{
		PromptTokens:     int(aws.ToInt32(u.InputTokens)),
		CompletionTokens: int(aws.ToInt32(u.OutputTokens)),
		TotalTokens:      int(aws.ToInt32(u.TotalTokens)),
	}
	if out.TotalTokens == 0 {
		out.TotalTokens = out.PromptTokens + out.CompletionTokens
	}
	return out
}

func finishReason(r types.StopReason) string {
	switch r {
	case types.StopReasonEndTurn, types.StopReasonStopSequence, "":
		return "stop"
	case types.StopReasonMaxTokens:
		return "length"
	case types.StopReasonToolUse:
		return "tool_calls"
	case types.StopReasonContentFiltered, types.StopReasonGuardrailIntervened:
		return "content_filter"
	default:
		return string(r)
	}
}

func (p *Bedrock) stream(ctx context.Context, req *llm.ChatRequest, model string) (*Result, error) {
	in, err := p.converseInput(req, model)
	if err != nil {
		return nil, &Error{Provider: p.name, Status: http.StatusBadRequest, Message: err.Error()}
	}
	sctx, cancel := context.WithCancel(ctx)
	out, err := p.client.ConverseStream(sctx, &bedrockruntime.ConverseStreamInput{
		ModelId:         in.ModelId,
		Messages:        in.Messages,
		System:          in.System,
		InferenceConfig: in.InferenceConfig,
		ToolConfig:      in.ToolConfig,
	})
	if err != nil {
		cancel()
		return nil, p.wrapErr(err)
	}
	eventStream := out.GetStream()
	if eventStream == nil {
		cancel()
		return nil, &Error{Provider: p.name, Message: "empty event stream"}
	}
	pr, pw := io.Pipe()
	go p.pumpStream(eventStream, pw, model)
	return &Result{
		Stream:   &bedrockEventStream{pr: pr, stream: eventStream, cancel: cancel},
		Model:    model,
		Provider: p.name,
	}, nil
}

// bedrockEventStream closes the pipe reader, cancels the AWS request and closes
// the Bedrock event stream.
type bedrockEventStream struct {
	pr     *io.PipeReader
	stream *bedrockruntime.ConverseStreamEventStream
	cancel context.CancelFunc
	once   sync.Once
}

func (s *bedrockEventStream) Read(p []byte) (int, error) { return s.pr.Read(p) }

func (s *bedrockEventStream) Close() error {
	var err error
	s.once.Do(func() {
		s.cancel()
		_ = s.pr.Close()
		err = s.stream.Close()
	})
	return err
}

// pumpStream turns Bedrock stream events into OpenAI SSE chunks.
func (p *Bedrock) pumpStream(stream *bedrockruntime.ConverseStreamEventStream, pw *io.PipeWriter, model string) {
	defer stream.Close()
	id := fmt.Sprintf("chatcmpl-bedrock-%d", time.Now().UnixNano())
	created := time.Now().Unix()

	write := func(delta map[string]any, finish *string, usage *llm.Usage) error {
		payload := map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   model,
		}
		if usage != nil {
			payload["choices"] = []any{}
			payload["usage"] = usage
		} else {
			choice := map[string]any{"index": 0, "delta": delta}
			if finish != nil {
				choice["finish_reason"] = *finish
			}
			payload["choices"] = []any{choice}
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		_, err = io.WriteString(pw, "data: "+string(raw)+"\n\n")
		return err
	}

	for ev := range stream.Events() {
		var err error
		switch e := ev.(type) {
		case *types.ConverseStreamOutputMemberContentBlockStart:
			if tu, ok := e.Value.Start.(*types.ContentBlockStartMemberToolUse); ok {
				idx := int(aws.ToInt32(e.Value.ContentBlockIndex))
				call := map[string]any{
					"index": idx,
					"id":    aws.ToString(tu.Value.ToolUseId),
					"type":  "function",
					"function": map[string]any{
						"name":      aws.ToString(tu.Value.Name),
						"arguments": "",
					},
				}
				err = write(map[string]any{"tool_calls": []any{call}}, nil, nil)
			}
		case *types.ConverseStreamOutputMemberContentBlockDelta:
			switch d := e.Value.Delta.(type) {
			case *types.ContentBlockDeltaMemberText:
				if d.Value == "" {
					continue
				}
				err = write(map[string]any{"content": d.Value}, nil, nil)
			case *types.ContentBlockDeltaMemberToolUse:
				if d.Value.Input == nil {
					continue
				}
				idx := int(aws.ToInt32(e.Value.ContentBlockIndex))
				call := map[string]any{
					"index":    idx,
					"function": map[string]any{"arguments": *d.Value.Input},
				}
				err = write(map[string]any{"tool_calls": []any{call}}, nil, nil)
			}
		case *types.ConverseStreamOutputMemberMessageStop:
			f := finishReason(e.Value.StopReason)
			err = write(map[string]any{}, &f, nil)
		case *types.ConverseStreamOutputMemberMetadata:
			if u := usageOf(e.Value.Usage); u != nil {
				err = write(nil, nil, u)
			}
		}
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
	}
	if err := stream.Err(); err != nil {
		_ = pw.CloseWithError(p.wrapErr(err))
		return
	}
	_, _ = io.WriteString(pw, "data: [DONE]\n\n")
	_ = pw.Close()
}

// wrapErr turns an AWS SDK error into a provider error with an HTTP status, so
// the gateway fallback rules apply. Network errors and timeouts have status 0
// and are retryable.
func (p *Bedrock) wrapErr(err error) *Error {
	var pe *Error
	if errors.As(err, &pe) {
		return pe
	}
	out := &Error{Provider: p.name, Message: err.Error(), Err: err}
	var respErr *smithyhttp.ResponseError
	if errors.As(err, &respErr) {
		out.Status = respErr.HTTPStatusCode()
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) {
			out.Message = apiErr.ErrorMessage()
		}
	}
	return out
}
