package envfile

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// OpenAIChoices defines the shared AI settings accepted by PinProfit.
func OpenAIChoices(key string) []string {
	switch key {
	case "LLM_PROVIDER":
		return []string{"openrouter", "openai"}
	case "TEXT_OPENAI_MODE":
		return []string{"standard", "flex", "batch"}
	case "PIN_OPENAI_MODE":
		return []string{"standard", "batch"}
	case "PIN_OPENAI_QUALITY":
		return []string{"low", "medium", "high", "xhigh", "max", "api_default"}
	case "PIN_OPENAI_COMPLEXITY":
		return []string{"low", "medium", "high", "api_default"}
	}
	return nil
}

func validateOpenAISetting(key, value string) error {
	if choices := OpenAIChoices(key); len(choices) != 0 {
		if !slices.Contains(choices, value) {
			return fmt.Errorf("%s: choose one of the permitted values", key)
		}
		return nil
	}
	switch key {
	case "TEXT_OPENAI_MODEL", "PIN_OPENAI_MODEL":
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s: model must not be empty", key)
		}
	case "TEXT_OPENAI_BATCH_MAX_SIZE", "PIN_OPENAI_BATCH_MAX_SIZE", "OPENAI_BATCH_MAX_RETRIES", "OPENAI_BATCH_RETRY_DELAY", "OPENAI_BATCH_POLL_INTERVAL", "OPENAI_BATCH_STALL_ALERT_MIN":
		n, err := strconv.ParseUint(value, 10, 63)
		min := uint64(1)
		if key == "OPENAI_BATCH_MAX_RETRIES" {
			min = 0
		}
		if err != nil || n < min || ((key == "TEXT_OPENAI_BATCH_MAX_SIZE" || key == "PIN_OPENAI_BATCH_MAX_SIZE") && n > 50000) {
			return fmt.Errorf("%s: invalid integer or out of range", key)
		}
	}
	return nil
}
