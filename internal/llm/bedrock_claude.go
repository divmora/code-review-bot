package llm

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

// What Claude on Bedrock takes differently from the other models there
// (issue #134).

// isClaude reports whether a Bedrock model is an Anthropic Claude model. The
// ID may carry an inference profile prefix or be an ARN. The ARN of an
// application inference profile doesn't name the model, so it isn't one.
func isClaude(model string) bool {
	return strings.Contains(strings.ToLower(model), "anthropic.claude")
}

// How the effort is sent to Claude. The model decides which one it takes: a
// rejected way is followed by the next.
const (
	effortTyped  = iota // Converse's own outputConfig.effort
	effortFields        // additionalModelRequestFields.output_config.effort
	effortOff           // the model has no effort setting
)

// claudeEffort is the effort for a Claude model, or "" to send none.
// Claude has no level "none"; "low" is the closest. An output_config in
// request_fields overrides reasoning_effort.
func (c ModelConfig) claudeEffort() string {
	if _, own := c.RequestFields["output_config"]; own {
		return ""
	}
	if c.ReasoningEffort == "none" {
		return "low"
	}
	return c.ReasoningEffort
}

// bedrockFields returns the additionalModelRequestFields and the typed
// effort for a request. Claude rejects the reasoning_effort field that the
// other models take.
func (c *bedrockClient) bedrockFields() (fields map[string]any, effort string) {
	if !isClaude(c.cfg.Model) {
		return c.cfg.extraFields(), ""
	}
	fields = maps.Clone(c.cfg.RequestFields)
	effort = c.cfg.claudeEffort()
	if effort == "" {
		return fields, ""
	}
	switch c.effortMode.Load() {
	case effortTyped:
		return fields, effort
	case effortFields:
		if fields == nil {
			fields = map[string]any{}
		}
		fields["output_config"] = map[string]any{"effort": effort}
	}
	return fields, ""
}

// jsonSchemaFormat asks for an answer that Bedrock holds to the schema.
func jsonSchemaFormat(s *Schema) (*types.OutputFormat, error) {
	b, err := json.Marshal(strictSchema(s.JSON))
	if err != nil {
		return nil, fmt.Errorf("bedrock: encode schema: %w", err)
	}
	def := types.JsonSchemaDefinition{Name: aws.String(schemaName(s)), Schema: aws.String(string(b))}
	if s.Description != "" {
		def.Description = aws.String(s.Description)
	}
	return &types.OutputFormat{
		Type:      types.OutputFormatTypeJsonSchema,
		Structure: &types.OutputFormatStructureMemberJsonSchema{Value: def},
	}, nil
}

// strictSchema returns a copy of a JSON Schema in the subset that native
// structured output takes: every object is closed, and the limits it
// rejects (such as minimum and maximum) are said in the description.
func strictSchema(s map[string]any) map[string]any {
	out := make(map[string]any, len(s)+1)
	var limits []string
	for k, v := range s {
		switch k {
		case "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf", "maxItems", "minItems", "uniqueItems":
			limits = append(limits, fmt.Sprintf("%s: %v", k, v))
		case "properties":
			props, ok := v.(map[string]any)
			if !ok {
				out[k] = v
				continue
			}
			strict := make(map[string]any, len(props))
			for name, p := range props {
				strict[name] = strictValue(p)
			}
			out[k] = strict
		case "items":
			out[k] = strictValue(v)
		default:
			out[k] = v
		}
	}
	if out["type"] == "object" {
		out["additionalProperties"] = false
	}
	if len(limits) > 0 {
		slices.Sort(limits)
		desc, _ := out["description"].(string)
		out["description"] = strings.TrimSpace(desc + " (" + strings.Join(limits, ", ") + ")")
	}
	return out
}

func strictValue(v any) any {
	if m, ok := v.(map[string]any); ok {
		return strictSchema(m)
	}
	return v
}

// schemaUnmet reports Bedrock's 400 for an answer that Claude could not
// bring in line with the schema. The request itself is fine, and sending it
// again can work.
func schemaUnmet(msg string) bool {
	return strings.Contains(msg, "could not be completed to match") || strings.Contains(msg, "schema_enforcement_failed")
}

// formatRejected reports a validation message about native structured output.
func formatRejected(msg string) bool {
	for _, s := range []string{"schema", "output_config", "outputconfig", "output config", "textformat", "structured output", "output format", "output_format"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// effortRejected reports a validation message about the effort. Haiku 5.5
// only names the value: "unknown variant `xhigh`, expected one of ...".
func effortRejected(msg, effort string) bool {
	return strings.Contains(msg, "effort") || strings.Contains(msg, "unknown variant `"+effort+"`")
}

// tierRejected reports a validation message about the service tier.
func tierRejected(msg string) bool {
	return strings.Contains(msg, "service tier") || strings.Contains(msg, "service_tier") || strings.Contains(msg, "servicetier")
}
