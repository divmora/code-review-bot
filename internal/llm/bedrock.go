package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go"
)

func init() {
	Register("bedrock", func(cfg ModelConfig, l *slog.Logger) (Client, error) { return newBedrock(cfg, l) })
}

// bedrockClient uses the Bedrock Converse API, which gives one request shape
// for every model family on Bedrock (Anthropic, Amazon Nova, OpenAI, Meta,
// Mistral, DeepSeek, Qwen, Moonshot, Z.AI, ...). Model may be a model ID, an
// inference profile ID (e.g. "us.<model-id>") or an ARN.
//
// Structured output uses Bedrock's JSON schema output for Claude and a
// forced tool call for the other models. A model that rejects one gets the
// next: JSON schema output, forced tool call, schema in the prompt. Models
// that reject system prompts get them in the messages. What a model rejects
// is detected on the first call and remembered.
//
// Prompt caching: with prompt_cache "system" (or "auto" on a model that
// takes cache points, see bedrockCachesExplicitly) a cache point follows
// the system prompt, so the tools and system prompt (the part that
// repeats across calls) are the cached prefix and the rest of the request
// is plain input. Without any cache point, Bedrock caches some models
// automatically and bills the whole prompt as a cache write on every call
// (issue #86). A model that rejects cache points is detected the same way
// as forced tool use and called without them from then on.
type bedrockClient struct {
	cfg ModelConfig
	rt  *bedrockruntime.Client
	log *slog.Logger

	noJSONSchema atomic.Bool
	noForcedTool atomic.Bool
	noSystem     atomic.Bool
	noCachePoint atomic.Bool
	noTier       atomic.Bool
	effortMode   atomic.Int32 // effortTyped, effortFields or effortOff
}

func newBedrock(cfg ModelConfig, logger *slog.Logger) (*bedrockClient, error) {
	opts := []func(*awsconfig.LoadOptions) error{}
	if cfg.Region != "" {
		opts = append(opts, awsconfig.WithRegion(cfg.Region))
	}
	if cfg.AWSProfile != "" {
		opts = append(opts, awsconfig.WithSharedConfigProfile(cfg.AWSProfile))
	}
	// Retries are handled by our wrapper so behaviour matches other providers.
	opts = append(opts, awsconfig.WithRetryMaxAttempts(1))
	awsCfg, err := awsconfig.LoadDefaultConfig(context.Background(), opts...)
	if err != nil {
		return nil, fmt.Errorf("load AWS config: %w", err)
	}
	if awsCfg.Region == "" {
		return nil, errors.New("AWS region is not set: use region in the model config or AWS_REGION")
	}
	rt := bedrockruntime.NewFromConfig(awsCfg, func(o *bedrockruntime.Options) {
		if cfg.BaseURL != "" {
			o.BaseEndpoint = aws.String(cfg.BaseURL)
		}
	})
	return &bedrockClient{cfg: cfg, rt: rt, log: logger}, nil
}

func (c *bedrockClient) Name() string { return "bedrock:" + c.cfg.Model }

// How a JSON answer is asked for (StructuredReporter).
const (
	modeJSONSchema = "json_schema"
	modeForcedTool = "forced_tool"
	modePrompt     = "prompt"
)

// StructuredMode implements StructuredReporter: json_schema for Claude and
// forced_tool for the rest, until the model rejects it.
func (c *bedrockClient) StructuredMode() string {
	switch {
	case isClaude(c.cfg.Model) && !c.noJSONSchema.Load():
		return modeJSONSchema
	case !c.noForcedTool.Load():
		return modeForcedTool
	}
	return modePrompt
}

// SchemaOutsidePrompt implements SchemaReporter.
func (c *bedrockClient) SchemaOutsidePrompt() bool { return c.StructuredMode() == modeJSONSchema }

func (c *bedrockClient) Complete(ctx context.Context, req Request) (*Response, error) {
	// Every rejection turns one thing off, so this ends.
	for attempt := 0; attempt < 8; attempt++ {
		mode := ""
		if req.nativeSchema() {
			mode = c.StructuredMode()
		}
		cache, tier := c.cachePoints(), c.serviceTier()
		effort := c.effortMode.Load()
		resp, err := c.converse(ctx, req, mode, tier, c.noSystem.Load(), cache)
		if err == nil {
			return resp, nil
		}
		if cache && cacheRejected(err) {
			c.noCachePoint.Store(true)
			continue
		}
		msg := strings.ToLower(validationMessage(err))
		switch {
		case msg == "":
			return nil, err
		case mode == modeJSONSchema && schemaUnmet(msg):
			return nil, fmt.Errorf("%w: %w", ErrNoJSON, err)
		case tier != "" && tierRejected(msg):
			c.noTier.Store(true)
			c.log.Warn("bedrock: the model does not take this service_tier; using the default tier", "model", c.cfg.Model, "service_tier", tier, "error", err)
		case isClaude(c.cfg.Model) && c.cfg.claudeEffort() != "" && effort < effortOff && effortRejected(msg, c.cfg.claudeEffort()):
			if c.effortMode.CompareAndSwap(effort, effort+1) && effort+1 == effortOff {
				c.log.Warn("bedrock: the model does not take reasoning_effort; using its default", "model", c.cfg.Model, "error", err)
			}
		case mode == modeJSONSchema && formatRejected(msg):
			c.noJSONSchema.Store(true)
			c.log.Warn("bedrock: the model does not take a JSON schema for its answer; using a forced tool call", "model", c.cfg.Model, "error", err)
		case mode == modeForcedTool && (strings.Contains(msg, "tool") || strings.Contains(msg, "toolchoice")):
			c.noForcedTool.Store(true)
		case !c.noSystem.Load() && req.System != "" && strings.Contains(msg, "system"):
			c.noSystem.Store(true)
		default:
			return nil, err
		}
	}
	return nil, fmt.Errorf("%s: model rejected every request shape", c.Name())
}

// serviceTier is the tier to ask for, or "" for the account's default.
func (c *bedrockClient) serviceTier() string {
	if c.noTier.Load() {
		return ""
	}
	return c.cfg.ServiceTier
}

// cachePoints reports whether requests carry a cache point after the
// system prompt.
func (c *bedrockClient) cachePoints() bool {
	switch {
	case c.noCachePoint.Load(), c.cfg.PromptCache == PromptCacheOff:
		return false
	case c.cfg.PromptCache == PromptCacheAuto:
		return bedrockCachesExplicitly(c.cfg.Model)
	}
	return true
}

// bedrockCachesExplicitly reports whether a Bedrock model accepts cache
// points: Amazon Nova and Anthropic Claude. Others tested so far reject
// them (Kimi K3.1 with a ValidationException, Kimi K2.5, DeepSeek, Qwen,
// gpt-oss, GLM, MiniMax and Mistral with a 403; issue #86), so "auto"
// does not spend a rejected call on them. The ID may carry an inference
// profile prefix ("us.", "in.", "global.") or be an ARN.
func bedrockCachesExplicitly(model string) bool {
	m := strings.ToLower(model)
	return strings.Contains(m, "amazon.nova") || isClaude(m)
}

// bedrockCachesAutomatically reports whether a Bedrock model caches the
// prompt without cache points: Kimi K3 and K3.1 write the whole prompt to
// the cache on every call and read back the longest matching prefix
// (issue #86).
func bedrockCachesAutomatically(model string) bool {
	return strings.Contains(strings.ToLower(model), "moonshotai.kimi-k3")
}

// CachesPrompts implements PromptCacher.
func (c *bedrockClient) CachesPrompts() bool {
	return bedrockCachesAutomatically(c.cfg.Model) || c.cachePoints()
}

func cachePointBlock() types.CachePointBlock {
	return types.CachePointBlock{Type: types.CachePointTypeDefault}
}

func (c *bedrockClient) converse(ctx context.Context, req Request, mode, tier string, systemInUser, cache bool) (*Response, error) {
	system := req.System
	if mode == modePrompt {
		system += schemaInstruction(req.Schema)
	}
	// One cache point: after the shared prefix when there is one (it covers
	// the system prompt too), else after the system prompt.
	prefix := req.Prefix
	in := &bedrockruntime.ConverseInput{ModelId: aws.String(c.cfg.Model)}
	if system != "" && !systemInUser {
		in.System = []types.SystemContentBlock{&types.SystemContentBlockMemberText{Value: system}}
		if cache && prefix == "" {
			in.System = append(in.System, &types.SystemContentBlockMemberCachePoint{Value: cachePointBlock()})
		}
	}
	plain := req
	plain.Prefix = ""
	msgs := plain.promptMessages()
	if prefix != "" && (len(msgs) == 0 || msgs[0].Role != User) {
		msgs = append([]Message{{Role: User}}, msgs...)
	}
	for i, m := range msgs {
		role := types.ConversationRoleUser
		if m.Role == Assistant {
			role = types.ConversationRoleAssistant
		}
		var content []types.ContentBlock
		if i == 0 && systemInUser && system != "" {
			// The system prompt leads the first message: keep it a block
			// of its own so the cache point can follow it.
			content = append(content, &types.ContentBlockMemberText{Value: "<instructions>\n" + system + "\n</instructions>\n\n"})
			if cache && prefix == "" {
				content = append(content, &types.ContentBlockMemberCachePoint{Value: cachePointBlock()})
			}
		}
		if i == 0 && prefix != "" {
			content = append(content, &types.ContentBlockMemberText{Value: prefix})
			if cache {
				content = append(content, &types.ContentBlockMemberCachePoint{Value: cachePointBlock()})
			}
		}
		if m.Content != "" || len(content) == 0 {
			content = append(content, &types.ContentBlockMemberText{Value: m.Content})
		}
		in.Messages = append(in.Messages, types.Message{Role: role, Content: content})
	}
	maxTok := req.MaxTokens
	if maxTok == 0 {
		maxTok = c.cfg.MaxTokens
	}
	inf := &types.InferenceConfiguration{MaxTokens: aws.Int32(int32(maxTok))}
	if t := firstTemp(req.Temperature, c.cfg.Temperature); t != nil {
		inf.Temperature = aws.Float32(float32(*t))
	}
	in.InferenceConfig = inf
	extra, effort := c.bedrockFields()
	if extra != nil {
		in.AdditionalModelRequestFields = document.NewLazyDocument(extra)
	}
	if effort != "" {
		in.OutputConfig = &types.OutputConfig{Effort: aws.String(effort)}
	}
	if tier != "" {
		in.ServiceTier = &types.ServiceTier{Type: types.ServiceTierType(tier)}
	}
	switch mode {
	case modeJSONSchema:
		format, err := jsonSchemaFormat(req.Schema)
		if err != nil {
			return nil, err
		}
		if in.OutputConfig == nil {
			in.OutputConfig = &types.OutputConfig{}
		}
		in.OutputConfig.TextFormat = format
	case modeForcedTool:
		name := schemaName(req.Schema)
		in.ToolConfig = &types.ToolConfiguration{
			Tools: []types.Tool{&types.ToolMemberToolSpec{Value: types.ToolSpecification{
				Name:        aws.String(name),
				Description: aws.String(firstNonEmpty(req.Schema.Description, "Return the result.")),
				InputSchema: &types.ToolInputSchemaMemberJson{Value: document.NewLazyDocument(req.Schema.JSON)},
			}}},
			ToolChoice: &types.ToolChoiceMemberTool{Value: types.SpecificToolChoice{Name: aws.String(name)}},
		}
	}

	cctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	out, err := c.rt.Converse(cctx, in)
	if err != nil {
		return nil, wrapAWSErr(err)
	}
	resp := &Response{Model: c.cfg.Model, StopReason: string(out.StopReason)}
	if out.Usage != nil {
		// Bedrock reports cache reads and writes apart from inputTokens;
		// InputTokens counts all three.
		u := out.Usage
		read, write := int(aws.ToInt32(u.CacheReadInputTokens)), int(aws.ToInt32(u.CacheWriteInputTokens))
		resp.Usage = Usage{
			InputTokens:           int(aws.ToInt32(u.InputTokens)) + read + write,
			OutputTokens:          int(aws.ToInt32(u.OutputTokens)),
			CachedInputTokens:     read,
			CacheWriteInputTokens: write,
		}
	}
	if err := truncated(c.Name(), req, c.cfg.MaxTokens, resp.StopReason, resp.Usage.OutputTokens); err != nil {
		return nil, err
	}
	if err := refused(c.Name(), resp.StopReason); err != nil {
		return nil, err
	}
	msg, ok := out.Output.(*types.ConverseOutputMemberMessage)
	if !ok {
		return nil, fmt.Errorf("bedrock: unexpected output type %T", out.Output)
	}
	var text strings.Builder
	for _, b := range msg.Value.Content {
		switch v := b.(type) {
		case *types.ContentBlockMemberText:
			text.WriteString(v.Value)
		case *types.ContentBlockMemberToolUse:
			if req.Schema != nil && resp.JSON == nil && v.Value.Input != nil {
				// MarshalSmithyDocument re-encodes the original JSON. Decoding
				// into `any` first would turn numbers into strings.
				raw, err := v.Value.Input.MarshalSmithyDocument()
				if err != nil {
					return nil, fmt.Errorf("bedrock: encode tool input: %w", err)
				}
				resp.JSON = json.RawMessage(raw)
			}
		}
	}
	resp.Text = text.String()
	if req.Schema != nil && resp.JSON == nil {
		raw, err := ExtractJSON(resp.Text)
		if err != nil {
			return nil, fmt.Errorf("%s (stopReason=%s): %w", c.Name(), out.StopReason, err)
		}
		resp.JSON = raw
	}
	return resp, nil
}

// cacheRejected reports whether Bedrock refused the request because of its
// cache point. Models without prompt caching (Kimi K2.5, for one) answer
// with a 403 AccessDeniedException ("... your request did not allow prompt
// caching"), others with a ValidationException naming the cache point.
func cacheRejected(err error) bool {
	var api smithy.APIError
	if !errors.As(err, &api) {
		return false
	}
	msg := strings.ToLower(api.ErrorMessage())
	switch api.ErrorCode() {
	case "AccessDeniedException":
		return strings.Contains(msg, "prompt caching")
	case "ValidationException":
		return strings.Contains(msg, "cach")
	}
	return false
}

// validationMessage returns the message of a Bedrock ValidationException,
// or "" for any other error.
func validationMessage(err error) string {
	var api smithy.APIError
	if errors.As(err, &api) && api.ErrorCode() == "ValidationException" {
		return api.ErrorMessage()
	}
	return ""
}

// awsErr marks throttling and server faults as retryable.
type awsErr struct{ error }

func (e awsErr) Unwrap() error { return e.error }

func (e awsErr) Retryable() bool {
	var api smithy.APIError
	if errors.As(e.error, &api) {
		switch api.ErrorCode() {
		case "ThrottlingException", "ServiceUnavailableException", "InternalServerException", "ModelNotReadyException", "ModelTimeoutException":
			return true
		}
		return api.ErrorFault() == smithy.FaultServer
	}
	return isNetErr(e.error)
}

func wrapAWSErr(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	return awsErr{fmt.Errorf("bedrock: %w", err)}
}
