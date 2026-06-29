// Legacy / development HTTP transport.
//
// The primary, hardened transport is now Chrome Native Messaging (native-host.ts),
// which has no open port. This Express server is kept only as an optional
// localhost debugging aid (e.g. curl-able endpoints) and shares the exact same
// business logic via handlers.ts. It is NOT required to run the extension.
//
// Start with: npm run dev:http
import express from "express";
import cors from "cors";
import http from "http";
import { dispatch, BadRequestError } from "./handlers.js";
import { closeDb } from "./database.js";
import { stopCopilotClient } from "./copilot.js";

const app = express();
const PORT = process.env.PORT || 3847;

// Request logging middleware
app.use((req, res, next) => {
  const start = Date.now();
  res.on("finish", () => {
    const duration = Date.now() - start;
    console.log(`${req.method} ${req.path} ${res.statusCode} ${duration}ms`);
  });
  next();
});

// Only allow requests from the Chrome extension (chrome-extension:// origin)
app.use(
  cors({
    origin: (origin, callback) => {
      if (!origin || origin.startsWith("chrome-extension://")) {
        callback(null, true);
      } else {
        callback(new Error("CORS blocked"));
      }
    },
  })
);
app.use(express.json({ limit: "1mb" }));

// Adapt a handler dispatch into an Express route.
function route(type: string, getPayload: (req: express.Request) => any) {
  return async (req: express.Request, res: express.Response) => {
    try {
      const data = await dispatch(type, getPayload(req));
      res.json(data);
    } catch (err: any) {
      const status = err instanceof BadRequestError ? 400 : 500;
      if (status === 500) console.error(`${type} error:`, err);
      res.status(status).json({ error: err.message });
    }
  };
}

app.get("/health", route("HEALTH", () => ({})));
app.post("/analyze", route("ANALYZE", (req) => req.body));
app.get(
  "/documents/:docId/target-tone",
  route("GET_TARGET_TONE", (req) => ({ docId: req.params.docId }))
);
app.put(
  "/documents/:docId/target-tone",
  route("SET_TARGET_TONE", (req) => ({
    docId: req.params.docId,
    tone: req.body.tone,
  }))
);
app.get(
  "/documents/:docId/last-result",
  route("GET_LAST_RESULT", (req) => ({ docId: req.params.docId }))
);
app.post("/chat", route("CHAT", (req) => req.body));
app.post("/fact-check/extract", route("FACT_CHECK_EXTRACT", (req) => req.body));
app.post("/fact-check/verify", route("FACT_CHECK_VERIFY", (req) => req.body));
app.post("/seo", route("SEO", (req) => req.body));
app.post("/ai-detect", route("AI_DETECT", (req) => req.body));
app.post(
  "/memory/suggestion-action",
  route("SUGGESTION_ACTION", (req) => req.body)
);
app.get("/memory/dashboard", route("GET_DASHBOARD", () => ({})));
app.get("/memory/summary", route("GET_MEMORY_SUMMARY", () => ({})));
app.get(
  "/memory/document/:docId",
  route("GET_DOCUMENT_HISTORY", (req) => ({ docId: req.params.docId }))
);
app.delete("/memory", route("CLEAR_ALL_MEMORY", () => ({})));
app.delete(
  "/memory/document/:docId",
  route("CLEAR_DOC_MEMORY", (req) => ({ docId: req.params.docId }))
);

const server = http.createServer(app);
server.listen(Number(PORT), "127.0.0.1", () => {
  console.log(
    `DraftPilot HTTP server (legacy) running on http://127.0.0.1:${PORT}`
  );
});

process.on("SIGINT", async () => {
  console.log("Shutting down...");
  server.close();
  closeDb();
  await stopCopilotClient();
  process.exit(0);
});

process.on("SIGTERM", async () => {
  server.close();
  closeDb();
  await stopCopilotClient();
  process.exit(0);
});
