// Verifies the client-side Flesch implementation against the SAME golden
// fixture the Go detector uses (server-go/internal/aidetect/testdata/
// flesch_vectors.json), locking the two ports together.
//
// The functions below are a verbatim copy of countSyllables/calculateFlesch in
// extension/sidepanel.js. If you change the Flesch logic in sidepanel.js, update
// this copy AND regenerate the fixture; the Go test suite then enforces that the
// Go port matches too.
//
// Runs with plain Node — no test framework/dependency required:
//   node extension/test/flesch_vectors.test.mjs

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";

// --- verbatim from extension/sidepanel.js ---
function countSyllables(word) {
  word = word.toLowerCase().replace(/[^a-z]/g, "");
  if (!word) return 0;
  if (word.length <= 3) return 1;
  word = word.replace(/(?:[^laeiouy]es|ed|[^laeiouy]e)$/, "");
  word = word.replace(/^y/, "");
  const matches = word.match(/[aeiouy]{1,2}/g);
  return matches ? matches.length : 1;
}

function fleschScore(text) {
  const sentences = text.split(/[.!?]+/).filter((s) => s.trim().length > 0);
  const words = text.split(/\s+/).filter((w) => w.replace(/[^a-zA-Z]/g, "").length > 0);
  const totalSyllables = words.reduce((sum, w) => sum + countSyllables(w), 0);
  const numSentences = Math.max(sentences.length, 1);
  const numWords = Math.max(words.length, 1);
  const score = 206.835 - 1.015 * (numWords / numSentences) - 84.6 * (totalSyllables / numWords);
  return Math.max(0, Math.min(100, Math.round(score)));
}
// --- end verbatim ---

const here = dirname(fileURLToPath(import.meta.url));
const fixturePath = join(here, "..", "..", "server-go", "internal", "aidetect", "testdata", "flesch_vectors.json");
const vectors = JSON.parse(readFileSync(fixturePath, "utf8"));

assert.ok(vectors.length > 0, "fixture is empty");
for (const { text, flesch } of vectors) {
  assert.equal(fleschScore(text), flesch, `Flesch mismatch for ${JSON.stringify(text)}`);
}

console.log(`OK: ${vectors.length} Flesch golden vectors match sidepanel.js`);
