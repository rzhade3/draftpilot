import { CopilotClient, approveAll } from "@github/copilot-sdk";
import { getUserPreferences, getDocumentHistory } from "./database.js";

let client: CopilotClient | null = null;

export async function getCopilotClient(): Promise<CopilotClient> {
  if (!client) {
    client = new CopilotClient();
    await client.start();
  }
  return client;
}

export async function stopCopilotClient(): Promise<void> {
  if (client) {
    await client.stop();
    client = null;
  }
}

// Model configuration per task — change models in one place
const MODEL_CONFIG = {
  analyze: "gpt-4.1",
  chat: "gpt-4.1",
  extractClaims: "gpt-4.1-mini",
  verifyClaim: "gpt-4.1",
  seo: "gpt-4.1",
};

// Allowlist for sessions that need no tools (pure LLM reasoning)
const NO_TOOLS: string[] = [];

// Allowlist for research sessions (fact-checking)
const RESEARCH_TOOLS = ["web_search"];

export interface Suggestion {
  id: string;
  category: "grammar" | "tone" | "style" | "clarity" | "conciseness";
  severity: "error" | "warning" | "info";
  originalText: string;
  replacement: string;
  explanation: string;
  paragraphIndex: number;
  contextBefore: string;
  contextAfter: string;
}

export interface AnalysisResult {
  suggestions: Suggestion[];
  overallTone: string;
  publishReady: boolean;
  publishReadySummary: string;
}

export interface FactCheckClaim {
  claim: string;
  sourceText: string;
  verdict: "supported" | "disputed" | "insufficient_evidence" | "unverifiable";
  confidence: "low" | "medium" | "high";
  sources: Array<{ url: string; title: string; snippet: string }>;
  explanation: string;
}

export interface FactCheckResult {
  claims: FactCheckClaim[];
  summary: string;
}

export interface SEOKeyword {
  keyword: string;
  relevance: "primary" | "secondary";
  rationale: string;
  inTitle: boolean;
  inHeadings: boolean;
  inBody: boolean;
  occurrences: number;
  status: "well-covered" | "underused" | "missing";
  recommendation: string;
}

export interface SEOResult {
  primaryTopic: string;
  coverageScore: number;
  summary: string;
  keywords: SEOKeyword[];
}

const VALID_CATEGORIES = new Set(["grammar", "tone", "style", "clarity", "conciseness"]);
const VALID_SEVERITIES = new Set(["error", "warning", "info"]);
const VALID_VERDICTS = new Set(["supported", "disputed", "insufficient_evidence", "unverifiable"]);
const VALID_CONFIDENCES = new Set(["low", "medium", "high"]);
const VALID_SEO_RELEVANCE = new Set(["primary", "secondary"]);
const VALID_SEO_STATUS = new Set(["well-covered", "underused", "missing"]);

// Cap suggestions so re-runs surface a stable, prioritized set rather than an
// ever-changing long tail of subjective nitpicks.
const MAX_SUGGESTIONS = 30;
// Deterministic priority ordering used when capping/sorting suggestions.
const SEVERITY_RANK: Record<string, number> = { error: 0, warning: 1, info: 2 };

function sanitizeSuggestion(raw: any, index: number): Suggestion {
  return {
    id: typeof raw.id === "string" ? raw.id : `s${index}`,
    category: VALID_CATEGORIES.has(raw.category) ? raw.category : "style",
    severity: VALID_SEVERITIES.has(raw.severity) ? raw.severity : "info",
    originalText: String(raw.originalText ?? ""),
    replacement: String(raw.replacement ?? ""),
    explanation: String(raw.explanation ?? ""),
    paragraphIndex: typeof raw.paragraphIndex === "number" ? raw.paragraphIndex : 0,
    contextBefore: String(raw.contextBefore ?? ""),
    contextAfter: String(raw.contextAfter ?? ""),
  };
}

function sanitizeAnalysisResult(raw: any): AnalysisResult {
  const suggestions = Array.isArray(raw.suggestions)
    ? raw.suggestions.map(sanitizeSuggestion)
    : [];

  // Make output stable across re-runs: drop duplicates, then sort by a fixed
  // priority (document order, then severity, then text) and cap the count.
  const seen = new Set<string>();
  const deduped = suggestions.filter((s: Suggestion) => {
    const key = `${s.paragraphIndex}|${s.originalText}|${s.replacement}`;
    if (seen.has(key)) return false;
    seen.add(key);
    return true;
  });

  deduped.sort((a: Suggestion, b: Suggestion) => {
    if (a.paragraphIndex !== b.paragraphIndex) return a.paragraphIndex - b.paragraphIndex;
    const sevDiff = (SEVERITY_RANK[a.severity] ?? 3) - (SEVERITY_RANK[b.severity] ?? 3);
    if (sevDiff !== 0) return sevDiff;
    if (a.contextBefore !== b.contextBefore) return a.contextBefore < b.contextBefore ? -1 : 1;
    return a.originalText < b.originalText ? -1 : a.originalText > b.originalText ? 1 : 0;
  });

  const capped = deduped.slice(0, MAX_SUGGESTIONS);

  return {
    suggestions: capped,
    overallTone: String(raw.overallTone ?? "neutral"),
    publishReady: Boolean(raw.publishReady),
    publishReadySummary: String(raw.publishReadySummary ?? ""),
  };
}

function sanitizeUrl(url: unknown): string | null {
  if (typeof url !== "string") return null;
  try {
    const parsed = new URL(url);
    if (parsed.protocol === "http:" || parsed.protocol === "https:") {
      return parsed.href;
    }
  } catch {}
  return null;
}

function sanitizeFactCheckResult(raw: any): FactCheckResult {
  const claims = Array.isArray(raw.claims)
    ? raw.claims.slice(0, 10).map((c: any): FactCheckClaim => {
        const sources = Array.isArray(c.sources)
          ? c.sources
              .slice(0, 5)
              .map((s: any) => {
                const url = sanitizeUrl(s.url);
                if (!url) return null;
                return {
                  url,
                  title: String(s.title ?? "").slice(0, 200),
                  snippet: String(s.snippet ?? "").slice(0, 300),
                };
              })
              .filter(Boolean)
          : [];

        return {
          claim: String(c.claim ?? "").slice(0, 500),
          sourceText: String(c.sourceText ?? "").slice(0, 200),
          verdict: VALID_VERDICTS.has(c.verdict) ? c.verdict : "unverifiable",
          confidence: VALID_CONFIDENCES.has(c.confidence) ? c.confidence : "low",
          sources: sources as Array<{ url: string; title: string; snippet: string }>,
          explanation: String(c.explanation ?? "").slice(0, 500),
        };
      })
    : [];

  return {
    claims,
    summary: String(raw.summary ?? `${claims.length} claim(s) checked`),
  };
}

function sanitizeSEOResult(raw: any): SEOResult {
  const keywords = Array.isArray(raw.keywords)
    ? raw.keywords.slice(0, 25).map((k: any): SEOKeyword => ({
        keyword: String(k.keyword ?? "").slice(0, 100),
        relevance: VALID_SEO_RELEVANCE.has(k.relevance) ? k.relevance : "secondary",
        rationale: String(k.rationale ?? "").slice(0, 300),
        inTitle: Boolean(k.inTitle),
        inHeadings: Boolean(k.inHeadings),
        inBody: Boolean(k.inBody),
        occurrences:
          typeof k.occurrences === "number" && k.occurrences >= 0
            ? Math.floor(k.occurrences)
            : 0,
        status: VALID_SEO_STATUS.has(k.status) ? k.status : "missing",
        recommendation: String(k.recommendation ?? "").slice(0, 300),
      }))
    : [];

  let coverageScore =
    typeof raw.coverageScore === "number" ? Math.round(raw.coverageScore) : 0;
  coverageScore = Math.max(0, Math.min(100, coverageScore));

  return {
    primaryTopic: String(raw.primaryTopic ?? "").slice(0, 200),
    coverageScore,
    summary: String(raw.summary ?? "").slice(0, 500),
    keywords,
  };
}

function buildAnalyzePrompt(docId?: string, targetTone?: string | null): string {
  let memorySection = "";

  if (docId) {
    const prefs = getUserPreferences();
    if (prefs.length > 0) {
      memorySection += `\nUser preferences (learned from past interactions):\n${prefs.map((p) => `- ${p}`).join("\n")}\n`;
    }

    const history = getDocumentHistory(docId);
    if (history.doc && (history.doc as any).analysis_count > 0) {
      memorySection += `\nThis document has been analyzed ${(history.doc as any).analysis_count} time(s) before.\n`;
    }
  }

  let toneSection = "";
  if (targetTone) {
    toneSection = `\nIMPORTANT: The user is targeting a "${targetTone}" tone for this document. When analyzing:
- Flag any passages that deviate from this target tone as "tone" category suggestions with specific replacement text
- In overallTone, describe the document's current tone AND note whether it matches the target
- Factor tone alignment into publishReady — a document that doesn't match its target tone is not ready to publish\n`;
  }

  return `You are a professional writing assistant. Analyze the following document text and return a JSON response with writing suggestions.
${memorySection}${toneSection}
Apply these rules deterministically — given the same document, you must always return the same set of suggestions:
- Scan the document exhaustively and in reading order; do not sample or pick only "interesting" issues.
- Only flag issues that violate an objective, nameable rule. Each suggestion's explanation must state the specific rule or concrete problem (e.g. "subject-verb agreement", "passive voice obscures the actor", "sentence exceeds 40 words").
- Do NOT flag subjective stylistic preferences, synonym swaps, or rephrasings that don't fix a clear grammar, clarity, conciseness, or tone problem. When in doubt, leave the text unchanged.
- Use severity consistently: "error" = objectively incorrect (grammar, spelling, agreement); "warning" = clear clarity/conciseness/tone problem; "info" = minor but rule-based improvement.
- Do not produce two suggestions that target the same span; merge them into one.
- Return at most ${MAX_SUGGESTIONS} suggestions. If more exist, keep the highest-severity ones in document order.

For each issue found, provide:
- id: a unique string id (e.g., "s1", "s2")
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
`;
}

export async function analyzeDocument(
  text: string,
  docId?: string,
  targetTone?: string | null
): Promise<AnalysisResult> {
  const copilot = await getCopilotClient();
  const session = await copilot.createSession({
    model: MODEL_CONFIG.analyze,
    availableTools: NO_TOOLS,
    onPermissionRequest: approveAll,
  });

  try {
    const prompt = buildAnalyzePrompt(docId, targetTone) + text;
    const response = await session.sendAndWait({ prompt });

    const content = response?.data?.content ?? "";
    const jsonMatch = content.match(/```(?:json)?\s*([\s\S]*?)```/) || [
      null,
      content,
    ];
    const parsed = JSON.parse(jsonMatch[1]!.trim());
    return sanitizeAnalysisResult(parsed);
  } finally {
    await session.disconnect();
  }
}

export async function chat(
  message: string,
  documentContext: string,
  history: Array<{ role: string; content: string }>
): Promise<string> {
  const copilot = await getCopilotClient();
  const session = await copilot.createSession({
    model: MODEL_CONFIG.chat,
    availableTools: NO_TOOLS,
    onPermissionRequest: approveAll,
  });

  const systemContext = `You are a helpful writing assistant embedded in a Google Docs editor. The user is working on a document and may ask you to help edit, rephrase, expand, or improve their writing.

Current document content:
---
${documentContext}
---

When suggesting edits, be specific about what text to change and what to change it to. You can also answer questions about writing style, tone, grammar rules, etc.

If the user asks you to make a change, respond with the change in this format:
SUGGESTED_EDIT:
Original: [exact text to find]
Replacement: [new text]
END_EDIT

You can include multiple SUGGESTED_EDIT blocks if needed. Include explanation outside the edit blocks.`;

  const fullPrompt =
    history.length > 0
      ? `${systemContext}\n\nConversation so far:\n${history.map((h) => `${h.role}: ${h.content}`).join("\n")}\n\nUser: ${message}`
      : `${systemContext}\n\nUser: ${message}`;

  try {
    const response = await session.sendAndWait({ prompt: fullPrompt });
    return response?.data?.content ?? "Sorry, I couldn't generate a response.";
  } finally {
    await session.disconnect();
  }
}

// --- Fact-Checking (two-step: extract claims, then verify with web search) ---

const MAX_CLAIMS = 50;

interface ExtractedClaim {
  claim: string;
  sourceText: string;
}

// Extract claims from text (no web access)
export async function extractClaims(text: string): Promise<ExtractedClaim[]> {
  const copilot = await getCopilotClient();
  const session = await copilot.createSession({
    model: MODEL_CONFIG.extractClaims,
    availableTools: NO_TOOLS,
    onPermissionRequest: approveAll,
  });

  try {
    const prompt = `You are a fact-checking assistant. Extract factual claims from the following text that can be verified with a web search.

Rules:
- Only extract objective, verifiable factual claims (dates, statistics, named events, quotes, scientific facts)
- A claim must be verifiable by an independent third party using external sources. If verifying it would require access to this specific document or knowledge of its author, do NOT extract it.
- Ignore opinions, advice, subjective statements, recommendations, and hypotheticals
- Ignore meta or self-referential statements that describe the document itself or what the author/text is doing (e.g., "In this blog post, we discuss...", "This article explains...", "Below we outline...")
- Ignore statements about the author's own intentions, plans, or actions
- Each claim must stand on its own as a checkable fact, independent of the surrounding narrative
- Deduplicate equivalent claims
- Return at most ${MAX_CLAIMS} claims, prioritizing the most important/impactful ones
- If there are no verifiable factual claims, return an empty list
- For each claim, include the approximate source text from the document

Return ONLY valid JSON:
{
  "claims": [
    { "claim": "concise statement to verify", "sourceText": "relevant excerpt from document" }
  ]
}

Document text:
${text}`;

    const response = await session.sendAndWait({ prompt });
    const content = response?.data?.content ?? "";
    const jsonMatch = content.match(/```(?:json)?\s*([\s\S]*?)```/) || [null, content];
    const parsed = JSON.parse(jsonMatch[1]!.trim());
    const raw = Array.isArray(parsed.claims) ? parsed.claims.slice(0, MAX_CLAIMS) : [];
    return raw.map((c: any) => ({
      claim: String(c.claim ?? ""),
      sourceText: String(c.sourceText ?? ""),
    }));
  } finally {
    await session.disconnect();
  }
}

// Verify a single claim using web search
export async function verifyClaim(claim: ExtractedClaim): Promise<FactCheckClaim> {
  const copilot = await getCopilotClient();
  const session = await copilot.createSession({
    model: MODEL_CONFIG.verifyClaim,
    availableTools: RESEARCH_TOOLS,
    onPermissionRequest: approveAll,
  });

  try {
    const prompt = `You are a fact-checking assistant with web search access. Verify the following claim by searching the web.

Claim: "${claim.claim}"
Source text from document: "${claim.sourceText}"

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
}`;

    const response = await session.sendAndWait({ prompt });
    const content = response?.data?.content ?? "";
    const jsonMatch = content.match(/```(?:json)?\s*([\s\S]*?)```/) || [null, content];
    const parsed = JSON.parse(jsonMatch[1]!.trim());

    const sources = Array.isArray(parsed.sources)
      ? parsed.sources.slice(0, 5).map((s: any) => {
          const url = sanitizeUrl(s.url);
          if (!url) return null;
          return { url, title: String(s.title ?? "").slice(0, 200), snippet: String(s.snippet ?? "").slice(0, 300) };
        }).filter(Boolean) as Array<{ url: string; title: string; snippet: string }>
      : [];

    return {
      claim: String(parsed.claim ?? claim.claim).slice(0, 500),
      sourceText: String(parsed.sourceText ?? claim.sourceText).slice(0, 200),
      verdict: VALID_VERDICTS.has(parsed.verdict) ? parsed.verdict : "unverifiable",
      confidence: VALID_CONFIDENCES.has(parsed.confidence) ? parsed.confidence : "low",
      sources,
      explanation: String(parsed.explanation ?? "").slice(0, 500),
    };
  } catch (err: any) {
    // Return a failed result rather than crashing the whole stream
    return {
      claim: claim.claim.slice(0, 500),
      sourceText: claim.sourceText.slice(0, 200),
      verdict: "unverifiable",
      confidence: "low",
      sources: [],
      explanation: `Verification failed: ${String(err.message ?? "unknown error")}`,
    };
  } finally {
    await session.disconnect();
  }
}

// --- SEO Coverage (semantic topic/keyword coverage with on-page placement hints) ---

export async function analyzeSEO(text: string): Promise<SEOResult> {
  const copilot = await getCopilotClient();
  const session = await copilot.createSession({
    model: MODEL_CONFIG.seo,
    availableTools: NO_TOOLS,
    onPermissionRequest: approveAll,
  });

  try {
    const prompt = `You are an SEO content strategist. Analyze the document below and recommend how to improve its topical/semantic coverage for search engines.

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
${text}`;

    const response = await session.sendAndWait({ prompt });
    const content = response?.data?.content ?? "";
    const jsonMatch = content.match(/```(?:json)?\s*([\s\S]*?)```/) || [null, content];
    const parsed = JSON.parse(jsonMatch[1]!.trim());
    return sanitizeSEOResult(parsed);
  } finally {
    await session.disconnect();
  }
}
