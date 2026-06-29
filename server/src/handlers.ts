// Shared business logic for DraftPilot, transport-agnostic.
//
// Both the native messaging host (native-host.ts) and the legacy HTTP server
// (index.ts) dispatch into these handlers so the two transports never drift.
// Handlers either return a JSON-serializable result or throw — validation
// problems throw BadRequestError (mapped to HTTP 400 by the legacy transport).

import { detectAIText } from "ai-text-detector";
import {
  analyzeDocument,
  chat,
  extractClaims,
  verifyClaim,
  analyzeSEO,
} from "./copilot.js";
import {
  upsertDocument,
  getTargetTone,
  setTargetTone,
  saveLastResult,
  getLastResult,
  recordAnalysis,
  recordSuggestionAction,
  saveChatMessage,
  getChatHistory,
  getDashboard,
  getDocumentHistory,
  getMemorySummary,
  clearMemory,
  clearDocumentMemory,
} from "./database.js";

export class BadRequestError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "BadRequestError";
  }
}

type Payload = Record<string, any>;

const VALID_ACTIONS = new Set(["accepted", "dismissed"]);
const VALID_CATEGORIES = new Set([
  "grammar",
  "tone",
  "style",
  "clarity",
  "conciseness",
]);
const VALID_SEVERITIES = new Set(["error", "warning", "info"]);
const VALID_SOURCES = new Set(["analyze", "chat"]);

async function doAnalyze(p: Payload) {
  const { text, docId, title } = p;
  if (!text || typeof text !== "string") {
    throw new BadRequestError("Missing 'text' field in request body");
  }

  if (docId) upsertDocument(docId, title);

  const targetTone = docId ? getTargetTone(docId) : null;
  const result = await analyzeDocument(text, docId, targetTone);

  if (docId) {
    const categoryCounts: Record<string, number> = {};
    for (const s of result.suggestions) {
      categoryCounts[s.category] = (categoryCounts[s.category] || 0) + 1;
    }
    const analysisId = recordAnalysis(docId, {
      suggestionCount: result.suggestions.length,
      categoryCounts,
      tone: result.overallTone,
      readabilityScore: 0,
      publishReady: result.publishReady,
    });
    saveLastResult(docId, result);
    return { ...result, analysisId };
  }
  return result;
}

async function doChat(p: Payload) {
  const { message, documentContext, docId, conversationId } = p;
  if (!message || typeof message !== "string") {
    throw new BadRequestError("Missing 'message' field in request body");
  }

  let history: Array<{ role: string; content: string }> = [];
  if (docId && conversationId) {
    upsertDocument(docId);
    history = getChatHistory(docId, conversationId);
    saveChatMessage(docId, conversationId, "user", message);
  }

  const response = await chat(message, documentContext || "", history);

  if (docId && conversationId) {
    saveChatMessage(docId, conversationId, "assistant", response);
  }

  return { response, conversationId };
}

async function doFactCheckExtract(p: Payload) {
  const { text, docId } = p;
  if (!text || typeof text !== "string") {
    throw new BadRequestError("Missing 'text' field");
  }
  if (docId) upsertDocument(docId);
  const claims = await extractClaims(text);
  return { claims };
}

async function doFactCheckVerify(p: Payload) {
  const { claim, sourceText } = p;
  if (!claim || typeof claim !== "string") {
    throw new BadRequestError("Missing 'claim' field");
  }
  return verifyClaim({ claim, sourceText: sourceText || "" });
}

async function doSEO(p: Payload) {
  const { text, docId } = p;
  if (!text || typeof text !== "string") {
    throw new BadRequestError("Missing 'text' field");
  }
  if (docId) upsertDocument(docId);
  return analyzeSEO(text);
}

function doAIDetect(p: Payload) {
  const { text } = p;
  if (!text || typeof text !== "string") {
    throw new BadRequestError("Missing 'text' field");
  }
  // Library requires minimum ~50 chars
  if (text.trim().length < 50) {
    return {
      score: 0,
      isAIGenerated: false,
      reasons: [
        "Text too short for reliable AI detection (need at least 50 characters)",
      ],
      perplexity: 0,
      burstiness: 0,
    };
  }
  try {
    const result: any = detectAIText(text);
    return {
      score: Math.max(
        0,
        Math.min(
          100,
          Math.round((result.confidence ?? result.score ?? 0) * 100)
        )
      ),
      isAIGenerated: Boolean(result.isAIGenerated),
      reasons: Array.isArray(result.reasons)
        ? result.reasons.map(String)
        : [],
      perplexity: Number(result.perplexityScore) || 0,
      burstiness: Number(result.burstinessScore) || 0,
    };
  } catch (err: any) {
    return {
      score: 0,
      isAIGenerated: false,
      reasons: [String(err.message || "Analysis could not be completed")],
      perplexity: 0,
      burstiness: 0,
    };
  }
}

function doGetTargetTone(p: Payload) {
  if (!p.docId) throw new BadRequestError("Missing 'docId'");
  return { tone: getTargetTone(p.docId) };
}

function doSetTargetTone(p: Payload) {
  const { docId, tone } = p;
  if (!docId) throw new BadRequestError("Missing 'docId'");
  if (tone !== null && tone !== undefined && typeof tone !== "string") {
    throw new BadRequestError("tone must be a string or null");
  }
  setTargetTone(docId, tone || null);
  return { ok: true };
}

function doGetLastResult(p: Payload) {
  if (!p.docId) throw new BadRequestError("Missing 'docId'");
  return { result: getLastResult(p.docId) };
}

function doSuggestionAction(p: Payload) {
  const {
    docId,
    analysisId,
    category,
    severity,
    originalText,
    replacement,
    action,
    source,
  } = p;
  if (!docId || !action || !VALID_ACTIONS.has(action)) {
    throw new BadRequestError("Missing or invalid required fields");
  }
  recordSuggestionAction({
    docId: String(docId),
    analysisId: analysisId != null ? Number(analysisId) : undefined,
    category: VALID_CATEGORIES.has(category) ? category : "style",
    severity: VALID_SEVERITIES.has(severity) ? severity : "info",
    originalText: String(originalText ?? ""),
    replacement: String(replacement ?? ""),
    action,
    source: VALID_SOURCES.has(source) ? source : "analyze",
  });
  return { success: true };
}

function doGetDocumentHistory(p: Payload) {
  if (!p.docId) throw new BadRequestError("Missing 'docId'");
  return getDocumentHistory(p.docId);
}

function doClearDocMemory(p: Payload) {
  if (!p.docId) throw new BadRequestError("Missing 'docId'");
  clearDocumentMemory(p.docId);
  return { success: true };
}

/**
 * Route a request type + payload to the matching handler.
 * Throws BadRequestError for unknown types or invalid input.
 */
export async function dispatch(type: string, payload: Payload = {}): Promise<any> {
  switch (type) {
    case "HEALTH":
      return { status: "ok" };
    case "ANALYZE":
      return doAnalyze(payload);
    case "GET_TARGET_TONE":
      return doGetTargetTone(payload);
    case "SET_TARGET_TONE":
      return doSetTargetTone(payload);
    case "GET_LAST_RESULT":
      return doGetLastResult(payload);
    case "CHAT":
      return doChat(payload);
    case "FACT_CHECK_EXTRACT":
      return doFactCheckExtract(payload);
    case "FACT_CHECK_VERIFY":
      return doFactCheckVerify(payload);
    case "SEO":
      return doSEO(payload);
    case "AI_DETECT":
      return doAIDetect(payload);
    case "SUGGESTION_ACTION":
      return doSuggestionAction(payload);
    case "GET_DASHBOARD":
      return getDashboard();
    case "GET_MEMORY_SUMMARY":
      return getMemorySummary();
    case "GET_DOCUMENT_HISTORY":
      return doGetDocumentHistory(payload);
    case "CLEAR_DOC_MEMORY":
      return doClearDocMemory(payload);
    case "CLEAR_ALL_MEMORY":
      clearMemory();
      return { success: true };
    default:
      throw new BadRequestError(`Unknown request type: ${type}`);
  }
}
