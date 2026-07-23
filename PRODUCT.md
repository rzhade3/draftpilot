# DraftPilot

## Register
product

## Purpose
AI-powered writing assistant for Google Docs, delivered as a Chrome extension sidepanel. Provides grammar/style suggestions, tone analysis, writing quality scoring, readability metrics, AI detection, fact-checking, SEO coverage analysis, and conversational editing — all inline with the writing workflow.

## Users
Writers, editors, and content creators working in Google Docs who want real-time writing feedback without leaving their document. They're mid-task, focused on producing clear, polished prose. Context: Chrome browser, sidepanel open alongside their doc, scanning for issues and accepting/dismissing fixes quickly.

## Brand Personality
Sharp, helpful, calm

## Anti-References
- Cluttered browser extensions with too many competing elements
- Busy, overwhelming UIs that distract from the writing task
- Generic SaaS dashboard aesthetics

## Design Principles
1. **Disappear into the task** — The tool should feel like a quiet expert sitting beside you, not demanding attention.
2. **Information on demand** — Show scores and suggestions only when relevant; progressive disclosure over always-visible density.
3. **Confidence through clarity** — Every label, score, and action should be immediately understandable. No ambiguity.

## Tech Stack
- Chrome Extension (Manifest V3)
- Vanilla JS/CSS (no framework, no build step for extension)
- Node.js/TypeScript server backend
- System font stack (-apple-system, BlinkMacSystemFont, "Segoe UI", Roboto)

## Color Palette
- Accent: Indigo (`#6366f1` / `#4f46e5` hover)
- Background: White (`#ffffff`) / Secondary (`#f8fafc`)
- Text: Slate (`#1e293b` primary / `#64748b` secondary)
- Semantic: Red (error), Amber (warning), Blue (info), Green (success)
- Border: Slate-200 (`#e2e8f0`)
