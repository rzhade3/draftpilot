// Package app holds the transport-agnostic business logic: request dispatch,
// prompt construction, model-output sanitization, and persistence coordination.
// Ported from the TypeScript handlers.ts + copilot.ts.
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/rzhade3/draftpilot/server-go/internal/ai"
	"github.com/rzhade3/draftpilot/server-go/internal/aidetect"
	"github.com/rzhade3/draftpilot/server-go/internal/store"
)

const (
	maxSuggestions = 30
	maxClaims      = 50
	chatHistoryLim = 20
)

// Model selection. Defaults match the original TypeScript backend. Because
// Chrome launches the native messaging host with a minimal environment (GUI
// apps on macOS don't inherit your shell), environment variables are unreliable
// here — so models are resolved with this precedence, highest first:
//
//  1. DRAFTPILOT_MODEL_* environment variable (useful for dev/testing)
//  2. "models" map in the config file (~/.draftpilot/config.json by default,
//     or $DRAFTPILOT_CONFIG) — the reliable mechanism for Chrome-launched hosts
//  3. built-in default
const (
	defaultModelAnalyze = "gpt-4.1"
	defaultModelChat    = "gpt-4.1"
	defaultModelExtract = "gpt-4.1-mini"
	defaultModelVerify  = "gpt-4.1"
	defaultModelSEO     = "gpt-4.1"
)

var researchTools = []string{"web_search"}

// models holds the resolved model IDs for each AI operation.
type models struct {
	analyze string
	chat    string
	extract string
	verify  string
	seo     string
}

// fileConfig mirrors the on-disk config file (~/.draftpilot/config.json).
type fileConfig struct {
	Models struct {
		Analyze string `json:"analyze"`
		Chat    string `json:"chat"`
		Extract string `json:"extract"`
		Verify  string `json:"verify"`
		SEO     string `json:"seo"`
	} `json:"models"`
	AIDetect struct {
		AbstainMinWords int      `json:"abstainMinWords"`
		AIThreshold     float64  `json:"aiThreshold"`
		TellPhrases     []string `json:"tellPhrases"`
	} `json:"aiDetect"`
}

// loadFileConfig reads the optional config file. A missing or unreadable file
// yields an empty config (all defaults), never an error.
func loadFileConfig() fileConfig {
	var cfg fileConfig
	path := strings.TrimSpace(os.Getenv("DRAFTPILOT_CONFIG"))
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return cfg
		}
		path = filepath.Join(home, ".draftpilot", "config.json")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg
	}
	_ = json.Unmarshal(data, &cfg) // ignore malformed config; fall back to defaults
	return cfg
}

// resolveModels applies the env > file > default precedence for each model.
func resolveModels() models {
	fc := loadFileConfig()
	pick := func(env, file, def string) string {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v
		}
		if v := strings.TrimSpace(file); v != "" {
			return v
		}
		return def
	}
	return models{
		analyze: pick("DRAFTPILOT_MODEL_ANALYZE", fc.Models.Analyze, defaultModelAnalyze),
		chat:    pick("DRAFTPILOT_MODEL_CHAT", fc.Models.Chat, defaultModelChat),
		extract: pick("DRAFTPILOT_MODEL_EXTRACT", fc.Models.Extract, defaultModelExtract),
		verify:  pick("DRAFTPILOT_MODEL_VERIFY", fc.Models.Verify, defaultModelVerify),
		seo:     pick("DRAFTPILOT_MODEL_SEO", fc.Models.SEO, defaultModelSEO),
	}
}

// BadRequestError signals invalid client input (HTTP 400 semantics).
type BadRequestError struct{ msg string }

func (e *BadRequestError) Error() string { return e.msg }
func badRequest(format string, a ...any) error {
	return &BadRequestError{msg: fmt.Sprintf(format, a...)}
}

type App struct {
	store    *store.Store
	ai       *ai.Client
	models   models
	detector aidetect.Detector
}

func New(s *store.Store, client *ai.Client) *App {
	return &App{
		store:    s,
		ai:       client,
		models:   resolveModels(),
		detector: aidetect.New(resolveAIDetectOptions()),
	}
}

// resolveAIDetectOptions reads optional AI-detection tuning from the config file,
// falling back to built-in defaults.
func resolveAIDetectOptions() aidetect.Options {
	opts := aidetect.DefaultOptions()
	fc := loadFileConfig()
	if fc.AIDetect.AbstainMinWords > 0 {
		opts.AbstainMinWords = fc.AIDetect.AbstainMinWords
	}
	if fc.AIDetect.AIThreshold > 0 {
		opts.AIThreshold = fc.AIDetect.AIThreshold
	}
	if len(fc.AIDetect.TellPhrases) > 0 {
		opts.TellPhrases = fc.AIDetect.TellPhrases
	}
	return opts
}

// Dispatch routes a request type + raw JSON payload to the matching handler.
func (a *App) Dispatch(ctx context.Context, reqType string, payload json.RawMessage) (any, error) {
	switch reqType {
	case "HEALTH":
		return map[string]string{"status": "ok"}, nil
	case "ANALYZE":
		return a.analyze(ctx, payload)
	case "GET_TARGET_TONE":
		return a.getTargetTone(payload)
	case "SET_TARGET_TONE":
		return a.setTargetTone(payload)
	case "COMPARE_TONE":
		return a.compareTone(ctx, payload)
	case "GET_LAST_RESULT":
		return a.getLastResult(payload)
	case "CHAT":
		return a.chat(ctx, payload)
	case "CLEAR_CONVERSATION":
		return a.clearConversation(payload)
	case "FACT_CHECK_EXTRACT":
		return a.factCheckExtract(ctx, payload)
	case "FACT_CHECK_VERIFY":
		return a.factCheckVerify(ctx, payload)
	case "SEO_ANALYZE":
		return a.seo(ctx, payload)
	case "AI_DETECT":
		return a.aiDetect(ctx, payload)
	case "SUGGESTION_ACTION":
		return a.suggestionAction(payload)
	case "GET_MEMORY_SUMMARY":
		return a.store.GetMemorySummary()
	case "CLEAR_DOC_MEMORY":
		return a.clearDocMemory(payload)
	case "CLEAR_ALL_MEMORY":
		if err := a.store.ClearMemory(); err != nil {
			return nil, err
		}
		return map[string]bool{"success": true}, nil
	default:
		return nil, badRequest("Unknown request type: %s", reqType)
	}
}

func decode(payload json.RawMessage, v any) error {
	if len(payload) == 0 {
		return nil
	}
	if err := json.Unmarshal(payload, v); err != nil {
		return badRequest("invalid payload: %v", err)
	}
	return nil
}

// --- Response / model types ---

type Suggestion struct {
	ID             string `json:"id"`
	Category       string `json:"category"`
	Severity       string `json:"severity"`
	OriginalText   string `json:"originalText"`
	Replacement    string `json:"replacement"`
	Explanation    string `json:"explanation"`
	ParagraphIndex int    `json:"paragraphIndex"`
	ContextBefore  string `json:"contextBefore"`
	ContextAfter   string `json:"contextAfter"`
}

type AnalysisResult struct {
	Suggestions         []Suggestion `json:"suggestions"`
	OverallTone         string       `json:"overallTone"`
	PublishReady        bool         `json:"publishReady"`
	PublishReadySummary string       `json:"publishReadySummary"`
}

type ToneAlignment struct {
	Matches     bool   `json:"matches"`
	Detected    string `json:"detected"`
	Explanation string `json:"explanation"`
}

type analyzeResponse struct {
	AnalysisResult
	AnalysisID *int64 `json:"analysisId,omitempty"`
}

// --- ANALYZE ---

type analyzePayload struct {
	Text  string  `json:"text"`
	DocID string  `json:"docId"`
	Title *string `json:"title"`
}

func (a *App) analyze(ctx context.Context, payload json.RawMessage) (any, error) {
	var p analyzePayload
	if err := decode(payload, &p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.Text) == "" {
		return nil, badRequest("Missing 'text' field in request body")
	}

	if p.DocID != "" {
		if err := a.store.UpsertDocument(p.DocID, p.Title); err != nil {
			return nil, err
		}
	}

	var targetTone *string
	if p.DocID != "" {
		t, err := a.store.GetTargetTone(p.DocID)
		if err != nil {
			return nil, err
		}
		targetTone = t
	}

	prompt := a.buildAnalyzePrompt(p.DocID, targetTone) + p.Text
	content, err := a.ai.Complete(ctx, a.models.analyze, nil, prompt)
	if err != nil {
		return nil, err
	}
	parsed, err := parseJSONObject(content)
	if err != nil {
		return nil, err
	}
	result := sanitizeAnalysisResult(parsed)

	if p.DocID == "" {
		return result, nil
	}

	categoryCounts := map[string]int{}
	for _, s := range result.Suggestions {
		categoryCounts[s.Category]++
	}
	analysisID, err := a.store.RecordAnalysis(p.DocID, store.AnalysisData{
		SuggestionCount:  len(result.Suggestions),
		CategoryCounts:   categoryCounts,
		Tone:             result.OverallTone,
		ReadabilityScore: 0,
		PublishReady:     result.PublishReady,
	})
	if err != nil {
		return nil, err
	}
	if raw, err := json.Marshal(result); err == nil {
		_ = a.store.SaveLastResult(p.DocID, string(raw))
	}
	return analyzeResponse{AnalysisResult: result, AnalysisID: &analysisID}, nil
}

func (a *App) buildAnalyzePrompt(docID string, targetTone *string) string {
	var memory strings.Builder
	if docID != "" {
		if prefs, err := a.store.GetUserPreferences(); err == nil && len(prefs) > 0 {
			memory.WriteString("\nUser preferences (learned from past interactions):\n")
			for _, p := range prefs {
				memory.WriteString("- " + p + "\n")
			}
		}
		if count, err := a.store.GetAnalysisCount(docID); err == nil && count > 0 {
			memory.WriteString(fmt.Sprintf("\nThis document has been analyzed %d time(s) before.\n", count))
		}
	}

	tone := ""
	if targetTone != nil && *targetTone != "" {
		tone = fmt.Sprintf(`
IMPORTANT: The user is targeting a "%s" tone for this document. When analyzing:
- Flag any passages that deviate from this target tone as "tone" category suggestions with specific replacement text
- In overallTone, describe the document's current tone in 2-3 words (e.g., "casual and friendly")
- Factor tone alignment into publishReady — a document that doesn't match its target tone is not ready to publish
`, *targetTone)
	}

	return fmt.Sprintf(`You are a professional writing assistant. Analyze the following document text and return a JSON response with writing suggestions.
%s%s
Apply these rules deterministically — given the same document, you must always return the same set of suggestions:
- Scan the document exhaustively and in reading order; do not sample or pick only "interesting" issues.
- Only flag issues that violate an objective, nameable rule. Each suggestion's explanation must state the specific rule or concrete problem (e.g. "subject-verb agreement", "passive voice obscures the actor", "sentence exceeds 40 words").
- Do NOT flag subjective stylistic preferences, synonym swaps, or rephrasings that don't fix a clear grammar, clarity, conciseness, or tone problem. When in doubt, leave the text unchanged.
- Use severity consistently: "error" = objectively incorrect (grammar, spelling, agreement); "warning" = clear clarity/conciseness/tone problem; "info" = minor but rule-based improvement.
- Do not produce two suggestions that target the same span; merge them into one.
- Return at most %d suggestions. If more exist, keep the highest-severity ones in document order.

For each issue found, provide:
- category: one of "grammar", "tone", "style", "clarity", "conciseness"
- severity: one of "error", "warning", "info"
- originalText: the exact text that should be changed
- replacement: the suggested replacement text
- explanation: a brief explanation naming the specific rule or problem this change fixes
- paragraphIndex: which paragraph (0-indexed) contains the issue
- contextBefore: ~20 chars before the issue for anchoring
- contextAfter: ~20 chars after the issue for anchoring

Also provide:
- overallTone: a 2-3 word description of the document's tone (e.g., "professional and formal", "casual and friendly")
- publishReady: boolean - true if the document has no errors and is polished enough to publish
- publishReadySummary: a brief sentence explaining the publish readiness assessment

Return ONLY valid JSON matching this schema:
{
  "suggestions": [...],
  "overallTone": "...",
  "publishReady": true/false,
  "publishReadySummary": "..."
}

Document text:
`, memory.String(), tone, maxSuggestions)
}

var severityRank = map[string]int{"error": 0, "warning": 1, "info": 2}

func sanitizeAnalysisResult(raw map[string]any) AnalysisResult {
	var suggestions []Suggestion
	if arr, ok := raw["suggestions"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				suggestions = append(suggestions, sanitizeSuggestion(m))
			}
		}
	}

	// Dedupe by (paragraphIndex, originalText, replacement).
	seen := map[string]bool{}
	deduped := suggestions[:0]
	for _, s := range suggestions {
		key := fmt.Sprintf("%d|%s|%s", s.ParagraphIndex, s.OriginalText, s.Replacement)
		if seen[key] {
			continue
		}
		seen[key] = true
		deduped = append(deduped, s)
	}

	// Stable priority sort: document order, then severity, then anchors.
	sort.SliceStable(deduped, func(i, j int) bool {
		a, b := deduped[i], deduped[j]
		if a.ParagraphIndex != b.ParagraphIndex {
			return a.ParagraphIndex < b.ParagraphIndex
		}
		ra, rb := rankOr(a.Severity), rankOr(b.Severity)
		if ra != rb {
			return ra < rb
		}
		if a.ContextBefore != b.ContextBefore {
			return a.ContextBefore < b.ContextBefore
		}
		return a.OriginalText < b.OriginalText
	})

	if len(deduped) > maxSuggestions {
		deduped = deduped[:maxSuggestions]
	}
	if deduped == nil {
		deduped = []Suggestion{}
	}

	// Assign IDs here — after dedup, sort, and truncation — so they are dense,
	// unique, and match final display order. IDs are only used by the extension
	// to name NamedRange anchors (DP_SUG:<id>); letting the model supply them
	// risked collisions (duplicate/repeated ids -> colliding anchor names ->
	// applying one suggestion could edit another's location).
	for i := range deduped {
		deduped[i].ID = fmt.Sprintf("s%d", i)
	}

	return AnalysisResult{
		Suggestions:         deduped,
		OverallTone:         asStringOr(raw["overallTone"], "neutral"),
		PublishReady:        asBool(raw["publishReady"]),
		PublishReadySummary: asString(raw["publishReadySummary"]),
	}
}

func rankOr(sev string) int {
	if r, ok := severityRank[sev]; ok {
		return r
	}
	return 3
}

var validCategories = set("grammar", "tone", "style", "clarity", "conciseness")
var validSeverities = set("error", "warning", "info")
var validVerdicts = set("supported", "disputed", "insufficient_evidence", "unverifiable")
var validConfidences = set("low", "medium", "high")
var validSEORelevance = set("primary", "secondary")
var validSEOStatus = set("well-covered", "underused", "missing")

func sanitizeSuggestion(raw map[string]any) Suggestion {
	return Suggestion{
		Category:       oneOf(asString(raw["category"]), validCategories, "style"),
		Severity:       oneOf(asString(raw["severity"]), validSeverities, "info"),
		OriginalText:   asString(raw["originalText"]),
		Replacement:    asString(raw["replacement"]),
		Explanation:    asString(raw["explanation"]),
		ParagraphIndex: asInt(raw["paragraphIndex"]),
		ContextBefore:  asString(raw["contextBefore"]),
		ContextAfter:   asString(raw["contextAfter"]),
	}
}

// --- Target tone / last result ---

type docIDPayload struct {
	DocID string `json:"docId"`
}

func (a *App) getTargetTone(payload json.RawMessage) (any, error) {
	var p docIDPayload
	_ = decode(payload, &p)
	if p.DocID == "" {
		return nil, badRequest("Missing 'docId'")
	}
	tone, err := a.store.GetTargetTone(p.DocID)
	if err != nil {
		return nil, err
	}
	return map[string]*string{"tone": tone}, nil
}

type setTonePayload struct {
	DocID string  `json:"docId"`
	Tone  *string `json:"tone"`
}

func (a *App) setTargetTone(payload json.RawMessage) (any, error) {
	var p setTonePayload
	if err := decode(payload, &p); err != nil {
		return nil, err
	}
	if p.DocID == "" {
		return nil, badRequest("Missing 'docId'")
	}
	tone := p.Tone
	if tone != nil && *tone == "" {
		tone = nil
	}
	if err := a.store.SetTargetTone(p.DocID, tone); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

// --- COMPARE_TONE ---
//
// Lightweight tone-alignment check. Instead of re-running a full analyze
// whenever the target or detected tone changes, we semantically compare the two
// short tone phrases and return only the alignment verdict for the tone pill.
// Passage-level tone fixes remain the job of analyze (as "tone" suggestions).

type compareTonePayload struct {
	TargetTone   string `json:"targetTone"`
	DetectedTone string `json:"detectedTone"`
}

type compareToneResponse struct {
	ToneAlignment *ToneAlignment `json:"toneAlignment"`
}

func (a *App) compareTone(ctx context.Context, payload json.RawMessage) (any, error) {
	var p compareTonePayload
	if err := decode(payload, &p); err != nil {
		return nil, err
	}
	target := strings.TrimSpace(p.TargetTone)
	detected := strings.TrimSpace(p.DetectedTone)
	// Nothing to compare against — no verdict.
	if target == "" || detected == "" {
		return compareToneResponse{ToneAlignment: nil}, nil
	}

	prompt := fmt.Sprintf(`You compare two short writing-tone descriptions and judge whether they align.

Target tone: "%s"
Detected tone: "%s"

Return ONLY valid JSON: {"matches": true/false, "detected": "...", "explanation": "..."}
- "matches": true if the detected tone semantically aligns with the target (same intent, not necessarily identical wording); otherwise false.
- "detected": echo the detected tone in 2-3 words.
- "explanation": one sentence describing the relationship (e.g., "Conversational and warm aligns with your approachable target" or "Academic and dense conflicts with your casual target").`, target, detected)

	content, err := a.ai.Complete(ctx, a.models.extract, nil, prompt)
	if err != nil {
		return nil, err
	}
	raw, err := parseJSONObject(content)
	if err != nil {
		return nil, err
	}
	alignment := &ToneAlignment{
		Matches:     asBool(raw["matches"]),
		Detected:    asStringOr(raw["detected"], detected),
		Explanation: asString(raw["explanation"]),
	}
	return compareToneResponse{ToneAlignment: alignment}, nil
}

func (a *App) getLastResult(payload json.RawMessage) (any, error) {
	var p docIDPayload
	_ = decode(payload, &p)
	if p.DocID == "" {
		return nil, badRequest("Missing 'docId'")
	}
	raw, err := a.store.GetLastResult(p.DocID)
	if err != nil {
		return nil, err
	}
	return map[string]json.RawMessage{"result": raw}, nil
}

// --- CHAT ---

type chatPayload struct {
	Message         string `json:"message"`
	DocumentContext string `json:"documentContext"`
	DocID           string `json:"docId"`
	ConversationID  string `json:"conversationId"`
}

func (a *App) chat(ctx context.Context, payload json.RawMessage) (any, error) {
	var p chatPayload
	if err := decode(payload, &p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.Message) == "" {
		return nil, badRequest("Missing 'message' field in request body")
	}

	var history []store.ChatMessage
	if p.DocID != "" && p.ConversationID != "" {
		_ = a.store.UpsertDocument(p.DocID, nil)
		h, err := a.store.GetChatHistory(p.DocID, p.ConversationID, chatHistoryLim)
		if err != nil {
			return nil, err
		}
		history = h
		_ = a.store.SaveChatMessage(p.DocID, p.ConversationID, "user", p.Message)
	}

	systemContext := fmt.Sprintf(`You are a helpful writing assistant embedded in a Google Docs editor. The user is working on a document and may ask you to help edit, rephrase, expand, or improve their writing.

Current document content:
---
%s
---

When suggesting edits, be specific about what text to change and what to change it to. You can also answer questions about writing style, tone, grammar rules, etc.

If the user asks you to make a change, respond with the change in this format:
SUGGESTED_EDIT:
Original: [exact text to find]
Replacement: [new text]
END_EDIT

You can include multiple SUGGESTED_EDIT blocks if needed. Include explanation outside the edit blocks.`, p.DocumentContext)

	var fullPrompt string
	if len(history) > 0 {
		var b strings.Builder
		for _, h := range history {
			b.WriteString(fmt.Sprintf("%s: %s\n", h.Role, h.Content))
		}
		fullPrompt = fmt.Sprintf("%s\n\nConversation so far:\n%s\nUser: %s", systemContext, b.String(), p.Message)
	} else {
		fullPrompt = fmt.Sprintf("%s\n\nUser: %s", systemContext, p.Message)
	}

	response, err := a.ai.Complete(ctx, a.models.chat, nil, fullPrompt)
	if err != nil {
		return nil, err
	}
	if response == "" {
		response = "Sorry, I couldn't generate a response."
	}

	if p.DocID != "" && p.ConversationID != "" {
		_ = a.store.SaveChatMessage(p.DocID, p.ConversationID, "assistant", response)
	}
	return map[string]string{"response": response, "conversationId": p.ConversationID}, nil
}

type clearConversationPayload struct {
	DocID          string `json:"docId"`
	ConversationID string `json:"conversationId"`
}

// clearConversation purges a single chat conversation's stored history so the
// user can start fresh. The client also rotates to a new conversationId, so
// this is a best-effort cleanup of the abandoned conversation's messages.
func (a *App) clearConversation(payload json.RawMessage) (any, error) {
	var p clearConversationPayload
	if err := decode(payload, &p); err != nil {
		return nil, err
	}
	if err := a.store.DeleteConversation(p.DocID, p.ConversationID); err != nil {
		return nil, err
	}
	return map[string]bool{"success": true}, nil
}

// --- Fact check ---

type ExtractedClaim struct {
	Claim      string `json:"claim"`
	SourceText string `json:"sourceText"`
}

type textDocPayload struct {
	Text  string `json:"text"`
	DocID string `json:"docId"`
}

func (a *App) factCheckExtract(ctx context.Context, payload json.RawMessage) (any, error) {
	var p textDocPayload
	if err := decode(payload, &p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.Text) == "" {
		return nil, badRequest("Missing 'text' field")
	}
	if p.DocID != "" {
		_ = a.store.UpsertDocument(p.DocID, nil)
	}

	prompt := fmt.Sprintf(`You are a fact-checking assistant. Extract factual claims from the following text that can be verified with a web search.

Rules:
- Only extract objective, verifiable factual claims (dates, statistics, named events, quotes, scientific facts)
- A claim must be verifiable by an independent third party using external sources. If verifying it would require access to this specific document or knowledge of its author, do NOT extract it.
- Ignore opinions, advice, subjective statements, recommendations, and hypotheticals
- Ignore meta or self-referential statements that describe the document itself or what the author/text is doing (e.g., "In this blog post, we discuss...", "This article explains...", "Below we outline...")
- Ignore statements about the author's own intentions, plans, or actions
- Each claim must stand on its own as a checkable fact, independent of the surrounding narrative
- Deduplicate equivalent claims
- Return at most %d claims, prioritizing the most important/impactful ones
- If there are no verifiable factual claims, return an empty list
- For each claim, include the approximate source text from the document

Return ONLY valid JSON:
{
  "claims": [
    { "claim": "concise statement to verify", "sourceText": "relevant excerpt from document" }
  ]
}

Document text:
%s`, maxClaims, p.Text)

	content, err := a.ai.Complete(ctx, a.models.extract, nil, prompt)
	if err != nil {
		return nil, err
	}
	parsed, err := parseJSONObject(content)
	if err != nil {
		return nil, err
	}
	claims := []ExtractedClaim{}
	if arr, ok := parsed["claims"].([]any); ok {
		for i, item := range arr {
			if i >= maxClaims {
				break
			}
			if m, ok := item.(map[string]any); ok {
				claims = append(claims, ExtractedClaim{
					Claim:      asString(m["claim"]),
					SourceText: asString(m["sourceText"]),
				})
			}
		}
	}
	return map[string][]ExtractedClaim{"claims": claims}, nil
}

type FactCheckSource struct {
	URL     string `json:"url"`
	Title   string `json:"title"`
	Snippet string `json:"snippet"`
}

type FactCheckResult struct {
	Claim       string            `json:"claim"`
	SourceText  string            `json:"sourceText"`
	Verdict     string            `json:"verdict"`
	Confidence  string            `json:"confidence"`
	Sources     []FactCheckSource `json:"sources"`
	Explanation string            `json:"explanation"`
}

type verifyPayload struct {
	Claim      string `json:"claim"`
	SourceText string `json:"sourceText"`
}

func (a *App) factCheckVerify(ctx context.Context, payload json.RawMessage) (any, error) {
	var p verifyPayload
	if err := decode(payload, &p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.Claim) == "" {
		return nil, badRequest("Missing 'claim' field")
	}

	prompt := fmt.Sprintf(`You are a fact-checking assistant with web search access. Verify the following claim by searching the web.

Claim: "%s"
Source text from document: "%s"

Steps:
1. Search for evidence using web_search
2. Evaluate whether the evidence supports, disputes, or is insufficient to verify the claim
3. Cite your sources with URLs

Return ONLY valid JSON:
{
  "claim": "the claim text",
  "sourceText": "the source text from the document",
  "verdict": "supported" | "disputed" | "insufficient_evidence" | "unverifiable",
  "confidence": "low" | "medium" | "high",
  "sources": [{ "url": "https://...", "title": "source title", "snippet": "relevant excerpt" }],
  "explanation": "brief explanation of the verdict"
}`, p.Claim, p.SourceText)

	// Mirror the TS behavior: on any failure, return an "unverifiable" result
	// rather than surfacing an error, so a single bad claim can't fail a batch.
	content, err := a.ai.Complete(ctx, a.models.verify, researchTools, prompt)
	if err != nil {
		return failedVerification(p, err), nil
	}
	parsed, err := parseJSONObject(content)
	if err != nil {
		return failedVerification(p, err), nil
	}

	sources := []FactCheckSource{}
	if arr, ok := parsed["sources"].([]any); ok {
		for i, item := range arr {
			if i >= 5 {
				break
			}
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			u := sanitizeURL(asString(m["url"]))
			if u == "" {
				continue
			}
			sources = append(sources, FactCheckSource{
				URL:     u,
				Title:   truncate(asString(m["title"]), 200),
				Snippet: truncate(asString(m["snippet"]), 300),
			})
		}
	}

	claim := asString(parsed["claim"])
	if claim == "" {
		claim = p.Claim
	}
	srcText := asString(parsed["sourceText"])
	if srcText == "" {
		srcText = p.SourceText
	}
	return FactCheckResult{
		Claim:       truncate(claim, 500),
		SourceText:  truncate(srcText, 200),
		Verdict:     oneOf(asString(parsed["verdict"]), validVerdicts, "unverifiable"),
		Confidence:  oneOf(asString(parsed["confidence"]), validConfidences, "low"),
		Sources:     sources,
		Explanation: truncate(asString(parsed["explanation"]), 500),
	}, nil
}

func failedVerification(p verifyPayload, err error) FactCheckResult {
	return FactCheckResult{
		Claim:       truncate(p.Claim, 500),
		SourceText:  truncate(p.SourceText, 200),
		Verdict:     "unverifiable",
		Confidence:  "low",
		Sources:     []FactCheckSource{},
		Explanation: fmt.Sprintf("Verification failed: %v", err),
	}
}

// --- SEO ---

type SEOKeyword struct {
	Keyword        string `json:"keyword"`
	Relevance      string `json:"relevance"`
	Rationale      string `json:"rationale"`
	InTitle        bool   `json:"inTitle"`
	InHeadings     bool   `json:"inHeadings"`
	InBody         bool   `json:"inBody"`
	Occurrences    int    `json:"occurrences"`
	Status         string `json:"status"`
	Recommendation string `json:"recommendation"`
}

type SEOResult struct {
	PrimaryTopic  string       `json:"primaryTopic"`
	CoverageScore int          `json:"coverageScore"`
	Summary       string       `json:"summary"`
	Keywords      []SEOKeyword `json:"keywords"`
}

func (a *App) seo(ctx context.Context, payload json.RawMessage) (any, error) {
	var p textDocPayload
	if err := decode(payload, &p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.Text) == "" {
		return nil, badRequest("Missing 'text' field")
	}
	if p.DocID != "" {
		_ = a.store.UpsertDocument(p.DocID, nil)
	}

	prompt := `You are an SEO content strategist. Analyze the document below and recommend how to improve its topical/semantic coverage for search engines.

Treat the first non-empty line (and any short heading-like lines) as the title/headings. Modern SEO rewards topical depth and semantic relevance, NOT keyword density. Do NOT encourage keyword stuffing or unnatural repetition.

Do the following:
- Identify the document's primary topic/search intent.
- Suggest the keywords and semantically related terms/entities that a strong, comprehensive piece on this topic would naturally cover. Include terms already present and important ones that are missing.
- Mark each keyword's relevance as "primary" (core to the topic) or "secondary" (supporting/related).
- For each keyword, assess on-page placement by checking whether it appears in the title, in headings, and in the body, and count approximate occurrences in the body.
- Set status: "well-covered" (present and naturally used), "underused" (present but weakly placed, e.g. missing from title/headings), or "missing" (not present but should be).
- Give a short, actionable recommendation for each keyword (e.g. "Add to an H2 and the intro", "Already well placed — no change needed"). Never recommend stuffing or hitting a density target.
- Provide an overall coverageScore from 0-100 reflecting how well the document covers its topic semantically, and a 1-2 sentence summary.

Return ONLY valid JSON matching this schema:
{
  "primaryTopic": "short description of the topic / search intent",
  "coverageScore": 0,
  "summary": "1-2 sentence overview",
  "keywords": [
    {
      "keyword": "term or phrase",
      "relevance": "primary" | "secondary",
      "rationale": "why this term matters for the topic",
      "inTitle": true,
      "inHeadings": false,
      "inBody": true,
      "occurrences": 0,
      "status": "well-covered" | "underused" | "missing",
      "recommendation": "actionable placement guidance"
    }
  ]
}

Document text:
` + p.Text

	content, err := a.ai.Complete(ctx, a.models.seo, nil, prompt)
	if err != nil {
		return nil, err
	}
	parsed, err := parseJSONObject(content)
	if err != nil {
		return nil, err
	}
	return sanitizeSEOResult(parsed), nil
}

func sanitizeSEOResult(raw map[string]any) SEOResult {
	keywords := []SEOKeyword{}
	if arr, ok := raw["keywords"].([]any); ok {
		for i, item := range arr {
			if i >= 25 {
				break
			}
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			occ := asInt(m["occurrences"])
			if occ < 0 {
				occ = 0
			}
			keywords = append(keywords, SEOKeyword{
				Keyword:        truncate(asString(m["keyword"]), 100),
				Relevance:      oneOf(asString(m["relevance"]), validSEORelevance, "secondary"),
				Rationale:      truncate(asString(m["rationale"]), 300),
				InTitle:        asBool(m["inTitle"]),
				InHeadings:     asBool(m["inHeadings"]),
				InBody:         asBool(m["inBody"]),
				Occurrences:    occ,
				Status:         oneOf(asString(m["status"]), validSEOStatus, "missing"),
				Recommendation: truncate(asString(m["recommendation"]), 300),
			})
		}
	}
	score := asInt(raw["coverageScore"])
	if score < 0 {
		score = 0
	} else if score > 100 {
		score = 100
	}
	return SEOResult{
		PrimaryTopic:  truncate(asString(raw["primaryTopic"]), 200),
		CoverageScore: score,
		Summary:       truncate(asString(raw["summary"]), 500),
		Keywords:      keywords,
	}
}

// --- AI detect (stubbed in the Go backend) ---

type aiDetectPayload struct {
	Text string `json:"text"`
}

func (a *App) aiDetect(ctx context.Context, payload json.RawMessage) (any, error) {
	var p aiDetectPayload
	if err := decode(payload, &p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.Text) == "" {
		return nil, badRequest("Missing 'text' field")
	}
	return a.detector.Detect(ctx, p.Text)
}

// --- Suggestion action / memory ---

var validActions = set("accepted", "dismissed")
var validSources = set("analyze", "chat")

type suggestionActionPayload struct {
	DocID        string `json:"docId"`
	AnalysisID   *int64 `json:"analysisId"`
	SuggestionID string `json:"suggestionId"`
	Category     string `json:"category"`
	Severity     string `json:"severity"`
	OriginalText string `json:"originalText"`
	Replacement  string `json:"replacement"`
	Action       string `json:"action"`
	Source       string `json:"source"`
}

func (a *App) suggestionAction(payload json.RawMessage) (any, error) {
	var p suggestionActionPayload
	if err := decode(payload, &p); err != nil {
		return nil, err
	}
	if p.DocID == "" || p.Action == "" || !validActions[p.Action] {
		return nil, badRequest("Missing or invalid required fields")
	}
	if err := a.store.RecordSuggestionAction(store.SuggestionAction{
		DocID:        p.DocID,
		AnalysisID:   p.AnalysisID,
		Category:     oneOf(p.Category, validCategories, "style"),
		Severity:     oneOf(p.Severity, validSeverities, "info"),
		OriginalText: p.OriginalText,
		Replacement:  p.Replacement,
		Action:       p.Action,
		Source:       oneOf(p.Source, validSources, "analyze"),
	}); err != nil {
		return nil, err
	}
	// A resolved (accepted/dismissed) suggestion must not reappear when the panel
	// reloads and re-fetches the stored analysis, so prune it from last_result.
	// Best-effort and atomic in the store; never fail the action over it.
	if p.SuggestionID != "" {
		_ = a.store.RemoveSuggestionFromLastResult(p.DocID, p.SuggestionID)
	}
	return map[string]bool{"success": true}, nil
}

func (a *App) clearDocMemory(payload json.RawMessage) (any, error) {
	var p docIDPayload
	_ = decode(payload, &p)
	if p.DocID == "" {
		return nil, badRequest("Missing 'docId'")
	}
	if err := a.store.ClearDocumentMemory(p.DocID); err != nil {
		return nil, err
	}
	return map[string]bool{"success": true}, nil
}

// --- coercion + parsing helpers ---

var fencedJSON = regexp.MustCompile("(?s)```(?:json)?\\s*(.*?)```")

// parseJSONObject extracts and parses a JSON object from a model response,
// tolerating ```json fenced blocks.
func parseJSONObject(content string) (map[string]any, error) {
	body := content
	if m := fencedJSON.FindStringSubmatch(content); m != nil {
		body = m[1]
	}
	body = strings.TrimSpace(body)
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		return nil, fmt.Errorf("failed to parse model JSON: %w", err)
	}
	return out, nil
}

func asString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	case float64:
		// Match JS Number->string for integers (no trailing .0).
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%v", t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

func asStringOr(v any, def string) string {
	if s := asString(v); s != "" {
		return s
	}
	return def
}

func asInt(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	default:
		return 0
	}
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func oneOf(v string, valid map[string]bool, def string) string {
	if valid[v] {
		return v
	}
	return def
}

func set(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, i := range items {
		m[i] = true
	}
	return m
}

func sanitizeURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	return u.String()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
