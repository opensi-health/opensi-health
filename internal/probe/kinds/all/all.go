// Package all registers every prober kind. The program imports this one
// package for its side effect and never names a kind itself.
package all

import (
	_ "github.com/opensi-health/opensi-health/internal/probe/kinds/anthropic" // llm.anthropic
	_ "github.com/opensi-health/opensi-health/internal/probe/kinds/bedrock"   // llm.bedrock
	_ "github.com/opensi-health/opensi-health/internal/probe/kinds/gemini"    // llm.gemini
	_ "github.com/opensi-health/opensi-health/internal/probe/kinds/httpkind"  // http
	_ "github.com/opensi-health/opensi-health/internal/probe/kinds/official"  // official
	_ "github.com/opensi-health/opensi-health/internal/probe/kinds/openai"    // llm.openai
)
