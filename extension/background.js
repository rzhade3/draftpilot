// --- Native messaging transport ---
//
// The backend runs as a Chrome Native Messaging host (no open network port).
// Chrome launches it on demand; we keep a single persistent port open so the
// server-side CopilotClient stays warm. Requests are multiplexed over the one
// stdin/stdout stream and correlated by a numeric `id`.
const NATIVE_HOST = "com.draftpilot.host";

let nativePort = null;
let nextRequestId = 1;
const pendingRequests = new Map();

function getNativePort() {
  if (nativePort) return nativePort;

  const port = chrome.runtime.connectNative(NATIVE_HOST);

  port.onMessage.addListener((msg) => {
    const { id, ok, data, error } = msg || {};
    const pending = pendingRequests.get(id);
    if (!pending) return;
    pendingRequests.delete(id);
    if (ok) pending.resolve(data);
    else pending.reject(new Error(error || "Native host error"));
  });

  port.onDisconnect.addListener(() => {
    const lastError = chrome.runtime.lastError;
    const message = lastError?.message || "Native host disconnected";
    nativePort = null;
    // Reject everything still in flight so callers don't hang.
    for (const pending of pendingRequests.values()) {
      pending.reject(new Error(message));
    }
    pendingRequests.clear();
  });

  nativePort = port;
  return port;
}

// Send a request to the native host and resolve with its `data` payload.
function nativeRequest(type, payload = {}) {
  return new Promise((resolve, reject) => {
    let port;
    try {
      port = getNativePort();
    } catch (err) {
      reject(new Error(`Native host unavailable: ${err.message}`));
      return;
    }
    const id = nextRequestId++;
    pendingRequests.set(id, { resolve, reject });
    try {
      port.postMessage({ id, type, payload });
    } catch (err) {
      pendingRequests.delete(id);
      reject(new Error(`Native host unavailable: ${err.message}`));
    }
  });
}

// --- Google Docs API via chrome.identity OAuth ---

// Get OAuth token using chrome.identity
function getAuthToken(interactive = true) {
  return new Promise((resolve, reject) => {
    chrome.identity.getAuthToken({ interactive }, (token) => {
      if (chrome.runtime.lastError) {
        reject(new Error(chrome.runtime.lastError.message));
      } else if (!token) {
        reject(new Error("No auth token received"));
      } else {
        resolve(token);
      }
    });
  });
}

// Extract document ID from a Google Docs URL
function extractDocId(url) {
  const match = url?.match(/\/document\/d\/([a-zA-Z0-9_-]+)/);
  return match ? match[1] : null;
}

// Extract tab ID from a Google Docs URL (e.g., ?tab=t.abc123)
function extractTabId(url) {
  const match = url?.match(/[?&]tab=t\.([a-zA-Z0-9_-]+)/);
  return match ? `t.${match[1]}` : null;
}

// Fetch document content via Google Docs API (with tabs support).
// `cache: "no-store"` is important: we read live named-range IDs and indices
// and immediately act on them, so a cached (stale) copy would point at
// named ranges/positions that no longer exist and make batchUpdate fail.
async function getDocumentText(docId) {
  const token = await getAuthToken();
  const apiUrl = `https://docs.googleapis.com/v1/documents/${docId}?includeTabsContent=true`;
  const opts = (t) => ({ headers: { Authorization: `Bearer ${t}` }, cache: "no-store" });
  const res = await fetch(apiUrl, opts(token));
  if (res.status === 401) {
    await new Promise((resolve) => chrome.identity.removeCachedAuthToken({ token }, resolve));
    const newToken = await getAuthToken();
    const retry = await fetch(apiUrl, opts(newToken));
    if (!retry.ok) throw new Error(`Docs API error: ${retry.status}`);
    return retry.json();
  }
  if (!res.ok) throw new Error(`Docs API error: ${res.status}`);
  return res.json();
}

// Find a specific tab in the document by tabId (searches nested child tabs)
function findTab(tabs, tabId) {
  if (!tabs || !tabId) return null;
  for (const tab of tabs) {
    if (tab.tabProperties?.tabId === tabId) return tab;
    if (tab.childTabs) {
      const found = findTab(tab.childTabs, tabId);
      if (found) return found;
    }
  }
  return null;
}

// Get the body content for a specific tab (or the first tab if no tabId)
function getTabBody(doc, tabId) {
  if (doc.tabs && doc.tabs.length > 0) {
    const tab = tabId ? findTab(doc.tabs, tabId) : doc.tabs[0];
    if (tab?.documentTab?.body) return tab.documentTab.body;
  }
  // Fallback: use doc.body (single-tab or includeTabsContent not supported)
  return doc.body || { content: [] };
}

// Get list of all tabs for display
function getTabList(doc) {
  if (!doc.tabs || doc.tabs.length <= 1) return [];
  const result = [];
  function walk(tabs, depth) {
    for (const tab of tabs) {
      result.push({
        tabId: tab.tabProperties?.tabId,
        title: tab.tabProperties?.title || "Untitled",
        depth,
      });
      if (tab.childTabs) walk(tab.childTabs, depth + 1);
    }
  }
  walk(doc.tabs, 0);
  return result;
}

// Extract plain text from a body object
function extractTextFromBody(body) {
  const content = body?.content || [];
  const texts = [];
  for (const element of content) {
    if (element.paragraph) {
      const paraText = element.paragraph.elements
        .map((el) => el.textRun?.content || "")
        .join("");
      texts.push(paraText);
    }
  }
  return texts.join("");
}

// Extract plain text from doc (uses tab-aware body)
function extractTextFromDoc(doc, tabId) {
  const body = getTabBody(doc, tabId);
  return extractTextFromBody(body);
}

// Named ranges created by DraftPilot are prefixed so we can find and clean them
// up. Chrome/Docs allows multiple ranges to share a name; we make each unique by
// embedding the (per-analysis) suggestion id.
const ANCHOR_PREFIX = "DP_SUG:";
const anchorName = (suggestionId) => `${ANCHOR_PREFIX}${suggestionId}`;

// Prefix for all DraftPilot debug logging so it's easy to filter in the
// service-worker console.
const LOG = "[DraftPilot]";

// Issue a Docs API batchUpdate, transparently refreshing the OAuth token on 401.
async function docsBatchUpdate(docId, requests) {
  if (!requests || requests.length === 0) return null;
  const url = `https://docs.googleapis.com/v1/documents/${docId}:batchUpdate`;
  const post = (token) =>
    fetch(url, {
      method: "POST",
      headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
      body: JSON.stringify({ requests }),
    });

  let token = await getAuthToken();
  let res = await post(token);
  if (res.status === 401) {
    await new Promise((resolve) => chrome.identity.removeCachedAuthToken({ token }, resolve));
    token = await getAuthToken();
    res = await post(token);
  }
  if (!res.ok) {
    const err = await res.json().catch(() => ({}));
    console.error(LOG, "docsBatchUpdate failed", res.status, err?.error?.message, requests);
    throw new Error(err.error?.message || `Docs API error: ${res.status}`);
  }
  return res.json();
}

// Build a flat string of the body's text plus a parallel array mapping each
// character back to its absolute document index. Because Docs indices are
// contiguous within a text run (char i of a run lives at run.startIndex + i),
// this lets us locate any substring — even one spanning multiple runs or
// paragraphs — and recover its precise document range.
function buildTextIndex(body) {
  const content = body?.content || [];
  let fullText = "";
  const map = []; // map[k] = document index of fullText[k]
  for (const element of content) {
    if (!element.paragraph) continue;
    for (const el of element.paragraph.elements) {
      const run = el.textRun?.content;
      if (!run) continue;
      for (let i = 0; i < run.length; i++) {
        fullText += run[i];
        map.push(el.startIndex + i);
      }
    }
  }
  return { fullText, map };
}

// Extract the document text covered by [startIndex, endIndex) within a body.
// Uses the same char→index map as buildTextIndex so it works across runs.
function getTextInRange(body, startIndex, endIndex) {
  const { fullText, map } = buildTextIndex(body);
  let out = "";
  for (let k = 0; k < map.length; k++) {
    if (map[k] >= startIndex && map[k] < endIndex) out += fullText[k];
  }
  return out;
}

// Locate originalText in the body, using surrounding context to disambiguate
// repeated occurrences. Tries progressively looser anchors:
//   contextBefore+original+contextAfter → contextBefore+original →
//   original+contextAfter → original (first match). Returns a {startIndex,
//   endIndex} document range, or null if not found.
function findRangeWithContext(body, { contextBefore = "", originalText, contextAfter = "" }) {
  if (!originalText) return null;
  const { fullText, map } = buildTextIndex(body);
  if (map.length === 0) return null;

  const rangeFor = (matchStart, offset) => {
    const start = matchStart + offset;
    const end = start + originalText.length;
    if (start < 0 || end > map.length) return null;
    return { startIndex: map[start], endIndex: map[end - 1] + 1 };
  };

  const attempts = [
    { needle: contextBefore + originalText + contextAfter, offset: contextBefore.length },
    { needle: contextBefore + originalText, offset: contextBefore.length },
    { needle: originalText + contextAfter, offset: 0 },
    { needle: originalText, offset: 0 },
  ];
  for (const { needle, offset } of attempts) {
    if (!needle) continue;
    const pos = fullText.indexOf(needle);
    if (pos !== -1) {
      const r = rangeFor(pos + offset, 0);
      if (r) return r;
    }
  }
  return null;
}

// Get the namedRanges map for a tab (or the doc root when not using tabs).
function getTabNamedRanges(doc, tabId) {
  if (doc.tabs && doc.tabs.length > 0) {
    const tab = tabId ? findTab(doc.tabs, tabId) : doc.tabs[0];
    if (tab?.documentTab) return tab.documentTab.namedRanges || {};
  }
  return doc.namedRanges || {};
}

// Find a single DraftPilot anchor by name. Returns { namedRangeId, startIndex,
// endIndex } for its first range, or null.
function findAnchor(doc, tabId, name) {
  const namedRanges = getTabNamedRanges(doc, tabId);
  const entry = namedRanges[name];
  const nr = entry?.namedRanges?.[0];
  const range = nr?.ranges?.[0];
  if (!nr || !range) return null;
  return {
    namedRangeId: nr.namedRangeId,
    startIndex: range.startIndex,
    endIndex: range.endIndex,
  };
}

// Collect the namedRangeIds of every DraftPilot anchor in the tab/doc.
function collectAnchorIds(doc, tabId) {
  const namedRanges = getTabNamedRanges(doc, tabId);
  const ids = [];
  for (const [name, entry] of Object.entries(namedRanges)) {
    if (!name.startsWith(ANCHOR_PREFIX)) continue;
    for (const nr of entry.namedRanges || []) {
      if (nr.namedRangeId) ids.push(nr.namedRangeId);
    }
  }
  return ids;
}



// Apply a text replacement via the Docs API batchUpdate.
//
// Targeting order (most to least precise):
//   1. NamedRange anchor (if suggestionId is given and its anchor still exists)
//      — Docs keeps the range's indices correct across prior edits, so this is
//      robust even after other suggestions have been applied.
//   2. Context-aware text search (contextBefore/contextAfter disambiguate
//      repeated occurrences).
//   3. First plain-text match.
//   4. replaceAllText — last resort only (may affect other occurrences).
async function applyReplacement(docId, { originalText, replacement, contextBefore, contextAfter, suggestionId }, tabId) {
  const doc = await getDocumentText(docId);
  const tabScope = tabId ? { tabId } : {};

  // 1. NamedRange anchor.
  const body = getTabBody(doc, tabId);
  if (suggestionId) {
    const anchor = findAnchor(doc, tabId, anchorName(suggestionId));
    // Only trust the anchor if it still spans a real, non-empty range AND that
    // range still holds the originalText. Docs auto-adjusts NamedRange indices
    // as the doc is edited, so an anchor can drift onto unrelated text; deleting
    // by a drifted range would replace the wrong span (looks like "it only
    // deleted"). Verifying the covered text guards against that.
    const usable =
      anchor &&
      Number.isInteger(anchor.startIndex) &&
      Number.isInteger(anchor.endIndex) &&
      anchor.endIndex > anchor.startIndex;
    if (usable) {
      const anchoredText = getTextInRange(body, anchor.startIndex, anchor.endIndex);
      const matches = !originalText || anchoredText === originalText;
      if (matches) {
        // The replacement itself is the only thing that must succeed. Deleting the
        // anchored content also removes the now-empty NamedRange, so we don't put
        // the (non-essential) deleteNamedRange in this atomic batch — if the
        // NamedRange id were stale it would abort the whole edit.
        const res = await docsBatchUpdate(docId, [
          { deleteContentRange: { range: { startIndex: anchor.startIndex, endIndex: anchor.endIndex, ...tabScope } } },
          { insertText: { location: { index: anchor.startIndex, ...tabScope }, text: replacement } },
        ]);
        // Best-effort cleanup in case the range lingered; never let it fail the apply.
        docsBatchUpdate(docId, [{ deleteNamedRange: { namedRangeId: anchor.namedRangeId } }]).catch(() => {});
        return res;
      }
      console.warn(LOG, "anchor drifted (text mismatch), using text search", { anchoredText, originalText });
    }
  }

  // 2/3. Context-aware search, then first-match fallback.
  const range =
    findRangeWithContext(body, { contextBefore, originalText, contextAfter }) ||
    findFirstTextRange(body, originalText);

  if (range) {
    return docsBatchUpdate(docId, [
      { deleteContentRange: { range: { startIndex: range.startIndex, endIndex: range.endIndex, ...tabScope } } },
      { insertText: { location: { index: range.startIndex, ...tabScope }, text: replacement } },
    ]);
  }

  // 4. Last resort: replaceAllText. Unlike the paths above this silently does
  // nothing when the text isn't found (occurrencesChanged: 0), so surface that
  // as an error instead of falsely reporting success.
  const replaceReq = { containsText: { text: originalText, matchCase: true }, replaceText: replacement };
  if (tabId) replaceReq.tabsCriteria = { tabIds: [tabId] };
  const result = await docsBatchUpdate(docId, [{ replaceAllText: replaceReq }]);
  const changed = result?.replies?.[0]?.replaceAllText?.occurrencesChanged || 0;
  if (!changed) {
    throw new Error("Couldn't locate the suggestion's text in the document (it may have been edited or deleted).");
  }
  return result;
}

// Create NamedRange anchors for a set of suggestions so they can be applied
// precisely later, even after intervening edits. Clears any stale DraftPilot
// anchors first (suggestion ids are only unique within one analysis). Each
// suggestion should have { id, originalText, contextBefore, contextAfter }.
// Suggestions whose text can't be located are skipped (they fall back to text
// search at apply time). Returns { placed, total }.
async function createAnchors(docId, tabId, suggestions) {
  const list = suggestions || [];
  const doc = await getDocumentText(docId);
  const body = getTabBody(doc, tabId);
  const tabScope = tabId ? { tabId } : {};

  const requests = [];
  // Remove stale anchors from a previous analysis.
  for (const namedRangeId of collectAnchorIds(doc, tabId)) {
    requests.push({ deleteNamedRange: { namedRangeId } });
  }

  let placed = 0;
  const skipped = [];
  for (const s of list) {
    if (!s?.id || !s.originalText) { skipped.push({ id: s?.id, reason: "no id/originalText" }); continue; }
    const range = findRangeWithContext(body, {
      contextBefore: s.contextBefore,
      originalText: s.originalText,
      contextAfter: s.contextAfter,
    });
    if (!range) { skipped.push({ id: s.id, reason: "text not found", originalText: s.originalText }); continue; }
    requests.push({
      createNamedRange: {
        name: anchorName(s.id),
        range: { startIndex: range.startIndex, endIndex: range.endIndex, ...tabScope },
      },
    });
    placed++;
  }

  console.log(LOG, "createAnchors", { total: list.length, placed, skipped });
  await docsBatchUpdate(docId, requests);
  return { placed, total: list.length };}

// Remove a single suggestion's anchor (e.g. when dismissed), if present.
async function removeAnchor(docId, tabId, suggestionId) {
  if (!suggestionId) return { removed: false };
  const doc = await getDocumentText(docId);
  const anchor = findAnchor(doc, tabId, anchorName(suggestionId));
  if (!anchor) return { removed: false };
  await docsBatchUpdate(docId, [{ deleteNamedRange: { namedRangeId: anchor.namedRangeId } }]);
  return { removed: true };
}

// Find the first occurrence of text across paragraph elements
// Handles text that may span multiple textRun elements within a paragraph
function findFirstTextRange(body, searchText) {
  const content = body?.content || [];

  // Build a flat list of {text, startIndex} from the doc
  for (const element of content) {
    if (!element.paragraph) continue;

    // Concatenate all textRuns in this paragraph
    let paraText = "";
    let paraStart = Infinity;
    const runs = [];
    for (const el of element.paragraph.elements) {
      if (el.textRun?.content) {
        if (paraStart === Infinity) paraStart = el.startIndex;
        runs.push({ text: el.textRun.content, startIndex: el.startIndex });
        paraText += el.textRun.content;
      }
    }

    // Search within the concatenated paragraph text
    const pos = paraText.indexOf(searchText);
    if (pos !== -1) {
      // Map back to document indices
      // paraText[pos] corresponds to paraStart + pos in the doc
      return {
        startIndex: paraStart + pos,
        endIndex: paraStart + pos + searchText.length,
      };
    }
  }

  // Also try searching across the entire extracted text for cross-paragraph matches
  const fullText = extractTextFromBody(body);
  const fullPos = fullText.indexOf(searchText);
  if (fullPos !== -1) {
    // Map fullPos back to document index by walking through elements
    let charCount = 0;
    for (const element of content) {
      if (!element.paragraph) continue;
      for (const el of element.paragraph.elements) {
        if (el.textRun?.content) {
          const runLen = el.textRun.content.length;
          if (charCount + runLen > fullPos) {
            const offset = fullPos - charCount;
            return {
              startIndex: el.startIndex + offset,
              endIndex: el.startIndex + offset + searchText.length,
            };
          }
          charCount += runLen;
        }
      }
    }
  }

  return null; // Not found — will fall back to replaceAllText
}

// --- Side panel & extension plumbing ---

// Disable the side panel globally by default — only enable on Google Docs tabs
chrome.sidePanel.setOptions({ enabled: false });

function isDocsUrl(url) {
  return url?.startsWith("https://docs.google.com/document/");
}

// Enable/disable side panel based on the current tab's URL
async function updateSidePanelForTab(tabId, url) {
  if (isDocsUrl(url)) {
    await chrome.sidePanel.setOptions({ tabId, path: "sidepanel.html", enabled: true });
  } else {
    await chrome.sidePanel.setOptions({ tabId, enabled: false });
  }
}

// When the user clicks the extension icon, open the side panel on Docs tabs
chrome.action.onClicked.addListener((tab) => {
  if (tab.id && isDocsUrl(tab.url)) {
    chrome.sidePanel.open({ tabId: tab.id });
  }
});

// When a tab finishes loading, toggle the side panel
chrome.tabs.onUpdated.addListener((tabId, changeInfo, tab) => {
  if (changeInfo.status === "complete") {
    updateSidePanelForTab(tabId, tab.url);
  }
});

// When the user switches tabs, toggle the side panel for the new active tab
chrome.tabs.onActivated.addListener(async (activeInfo) => {
  try {
    const tab = await chrome.tabs.get(activeInfo.tabId);
    updateSidePanelForTab(activeInfo.tabId, tab.url);
  } catch {}
});

// Serialize replacement requests to prevent race conditions
let replacementQueue = Promise.resolve();

// Handle messages
chrome.runtime.onMessage.addListener((message, sender, sendResponse) => {
  if (message.type === "CHECK_AUTH") {
    // Try to get a token non-interactively to see if user is signed in
    getAuthToken(false)
      .then((token) => sendResponse({ authenticated: true }))
      .catch(() => sendResponse({ authenticated: false }));
    return true;
  }

  if (message.type === "SIGN_IN") {
    // Trigger interactive OAuth flow
    getAuthToken(true)
      .then((token) => sendResponse({ authenticated: true }))
      .catch((err) => sendResponse({ authenticated: false, error: err.message }));
    return true;
  }

  if (message.type === "HEALTH_CHECK") {
    nativeRequest("HEALTH")
      .then(sendResponse)
      .catch((err) => sendResponse({ error: err.message }));
    return true;
  }

  if (message.type === "GET_DOC_TEXT") {
    chrome.tabs.query({ active: true, currentWindow: true }, async (tabs) => {
      try {
        const url = tabs[0]?.url;
        const docId = extractDocId(url);
        if (!docId) {
          sendResponse({ error: "Not a Google Docs page" });
          return;
        }
        const tabId = extractTabId(url);
        const doc = await getDocumentText(docId);
        const text = extractTextFromDoc(doc, tabId);
        const tabList = getTabList(doc);
        sendResponse({ text, docId, tabId, tabList });
      } catch (err) {
        sendResponse({ error: err.message });
      }
    });
    return true;
  }

  if (message.type === "ANALYZE") {
    handleAnalyze(message.text, message.docId).then(sendResponse).catch((err) =>
      sendResponse({ error: err.message })
    );
    return true;
  }

  if (message.type === "CHAT") {
    handleChat(message.message, message.documentContext, message.docId, message.conversationId)
      .then(sendResponse)
      .catch((err) => sendResponse({ error: err.message }));
    return true;
  }

  if (message.type === "SUGGESTION_ACTION") {
    handleSuggestionAction(message.data).then(sendResponse).catch((err) =>
      sendResponse({ error: err.message })
    );
    return true;
  }

  if (message.type === "GET_MEMORY_SUMMARY") {
    handleGetMemorySummary().then(sendResponse).catch((err) =>
      sendResponse({ error: err.message })
    );
    return true;
  }

  if (message.type === "CLEAR_CONVERSATION") {
    handleClearConversation(message.docId, message.conversationId)
      .then(sendResponse)
      .catch((err) => sendResponse({ error: err.message }));
    return true;
  }

  if (message.type === "CLEAR_DOC_MEMORY") {
    handleClearMemory(message.docId).then(sendResponse).catch((err) =>
      sendResponse({ error: err.message })
    );
    return true;
  }

  if (message.type === "CLEAR_ALL_MEMORY") {
    handleClearAllMemory().then(sendResponse).catch((err) =>
      sendResponse({ error: err.message })
    );
    return true;
  }

  if (message.type === "AI_DETECT") {
    handleAIDetect(message.text).then(sendResponse).catch((err) =>
      sendResponse({ error: err.message })
    );
    return true;
  }

  if (message.type === "SEO_ANALYZE") {
    handleSEO(message.text, message.docId).then(sendResponse).catch((err) =>
      sendResponse({ error: err.message })
    );
    return true;
  }

  if (message.type === "FACT_CHECK_EXTRACT") {
    handleFactCheckExtract(message.text, message.docId).then(sendResponse).catch((err) =>
      sendResponse({ error: err.message })
    );
    return true;
  }

  if (message.type === "FACT_CHECK_VERIFY") {
    handleFactCheckVerify(message.claim, message.sourceText).then(sendResponse).catch((err) =>
      sendResponse({ error: err.message })
    );
    return true;
  }

  if (message.type === "GET_TARGET_TONE") {
    handleGetTargetTone(message.docId).then(sendResponse).catch((err) =>
      sendResponse({ error: err.message })
    );
    return true;
  }

  if (message.type === "GET_LAST_RESULT") {
    handleGetLastResult(message.docId).then(sendResponse).catch((err) =>
      sendResponse({ error: err.message })
    );
    return true;
  }

  if (message.type === "SET_TARGET_TONE") {
    handleSetTargetTone(message.docId, message.tone).then(sendResponse).catch((err) =>
      sendResponse({ error: err.message })
    );
    return true;
  }

  if (message.type === "COMPARE_TONE") {
    handleCompareTone(message.targetTone, message.detectedTone).then(sendResponse).catch((err) =>
      sendResponse({ error: err.message })
    );
    return true;
  }

  if (message.type === "APPLY_SUGGESTION") {
    chrome.tabs.query({ active: true, currentWindow: true }, (tabs) => {
      const url = tabs[0]?.url;
      const docId = extractDocId(url);
      if (!docId) {
        sendResponse({ error: "Not a Google Docs page" });
        return;
      }
      const tabId = extractTabId(url);
      const payload = {
        originalText: message.originalText,
        replacement: message.replacement,
        contextBefore: message.contextBefore,
        contextAfter: message.contextAfter,
        suggestionId: message.suggestionId,
      };
      replacementQueue = replacementQueue
        .then(() => applyReplacement(docId, payload, tabId))
        .then((result) => sendResponse({ success: true, result }))
        .catch((err) => sendResponse({ error: err.message }));
    });
    return true;
  }

  if (message.type === "PLACE_ANCHORS") {
    chrome.tabs.query({ active: true, currentWindow: true }, (tabs) => {
      const url = tabs[0]?.url;
      const docId = extractDocId(url);
      if (!docId) {
        sendResponse({ error: "Not a Google Docs page" });
        return;
      }
      const tabId = extractTabId(url);
      replacementQueue = replacementQueue
        .then(() => createAnchors(docId, tabId, message.suggestions))
        .then((result) => sendResponse({ success: true, ...result }))
        .catch((err) => sendResponse({ error: err.message }));
    });
    return true;
  }

  if (message.type === "REMOVE_ANCHOR") {
    chrome.tabs.query({ active: true, currentWindow: true }, (tabs) => {
      const url = tabs[0]?.url;
      const docId = extractDocId(url);
      if (!docId) {
        sendResponse({ error: "Not a Google Docs page" });
        return;
      }
      const tabId = extractTabId(url);
      replacementQueue = replacementQueue
        .then(() => removeAnchor(docId, tabId, message.suggestionId))
        .then((result) => sendResponse({ success: true, ...result }))
        .catch((err) => sendResponse({ error: err.message }));
    });
    return true;
  }
});

async function handleAnalyze(text, docId) {
  return nativeRequest("ANALYZE", { text, docId });
}

async function handleGetTargetTone(docId) {
  return nativeRequest("GET_TARGET_TONE", { docId });
}

async function handleSetTargetTone(docId, tone) {
  return nativeRequest("SET_TARGET_TONE", { docId, tone });
}

async function handleCompareTone(targetTone, detectedTone) {
  return nativeRequest("COMPARE_TONE", { targetTone, detectedTone });
}

async function handleGetLastResult(docId) {
  return nativeRequest("GET_LAST_RESULT", { docId });
}

async function handleChat(message, documentContext, docId, conversationId) {
  return nativeRequest("CHAT", { message, documentContext, docId, conversationId });
}

async function handleSuggestionAction(data) {
  return nativeRequest("SUGGESTION_ACTION", data);
}

async function handleGetMemorySummary() {
  return nativeRequest("GET_MEMORY_SUMMARY");
}

async function handleClearMemory(docId) {
  return nativeRequest("CLEAR_DOC_MEMORY", { docId });
}

async function handleClearConversation(docId, conversationId) {
  return nativeRequest("CLEAR_CONVERSATION", { docId, conversationId });
}

async function handleClearAllMemory() {
  return nativeRequest("CLEAR_ALL_MEMORY");
}

async function handleAIDetect(text) {
  return nativeRequest("AI_DETECT", { text });
}

async function handleSEO(text, docId) {
  return nativeRequest("SEO_ANALYZE", { text, docId });
}

async function handleFactCheckExtract(text, docId) {
  return nativeRequest("FACT_CHECK_EXTRACT", { text, docId });
}

async function handleFactCheckVerify(claim, sourceText) {
  return nativeRequest("FACT_CHECK_VERIFY", { claim, sourceText });
}
