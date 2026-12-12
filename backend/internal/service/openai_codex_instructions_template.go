package service

import (
	"bytes"
	"fmt"
	"strings"
	"text/template"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
)

type forcedCodexInstructionsTemplateData struct {
	ExistingInstructions string
	OriginalModel        string
	NormalizedModel      string
	BillingModel         string
	UpstreamModel        string
}

func applyForcedCodexInstructionsTemplate(
	reqBody map[string]any,
	templateText string,
	data forcedCodexInstructionsTemplateData,
) (bool, error) {
	input, _ := reqBody["input"].([]any)
	continuation, _ := reqBody["previous_response_id"].(string)
	usePrefix := openai.UsesTurnScopedInstructions(data.UpstreamModel) && strings.TrimSpace(continuation) == ""
	var leading map[string]any
	if usePrefix {
		data.ExistingInstructions, leading = leadingCodexDeveloperInstructions(input)
	}
	rendered, err := renderForcedCodexInstructionsTemplate(templateText, data)
	if err != nil {
		return false, err
	}
	if rendered == "" {
		return false, nil
	}
	if usePrefix {
		if leading != nil {
			if data.ExistingInstructions == rendered {
				return false, nil
			}
			// Keep per-block metadata (including caller cache breakpoints).
			// A template cannot safely collapse multiple annotated blocks.
			if parts, ok := leading["content"].([]any); ok && len(parts) == 1 {
				if part, ok := parts[0].(map[string]any); ok {
					part["text"] = rendered
					return true, nil
				}
			}
			leading["content"] = []any{map[string]any{"type": "input_text", "text": rendered}}
		} else {
			input = insertCodexDeveloperInstructions(input, rendered)
		}
		reqBody["input"] = input
		return true, nil
	}

	existing, _ := reqBody["instructions"].(string)
	if strings.TrimSpace(existing) == rendered {
		return false, nil
	}

	reqBody["instructions"] = rendered
	return true, nil
}

func renderForcedCodexInstructionsTemplate(
	templateText string,
	data forcedCodexInstructionsTemplateData,
) (string, error) {
	tmpl, err := template.New("forced_codex_instructions").Option("missingkey=zero").Parse(templateText)
	if err != nil {
		return "", fmt.Errorf("parse forced codex instructions template: %w", err)
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("render forced codex instructions template: %w", err)
	}

	return strings.TrimSpace(buf.String()), nil
}
