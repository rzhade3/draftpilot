---
target: extension/sidepanel.html
total_score: 23
p0_count: 0
p1_count: 1
timestamp: 2026-07-23T04-27-45Z
slug: extension-sidepanel-html
---
## Design Health Score

| # | Heuristic | Score | Key Issue |
|---|-----------|-------|-----------|
| 1 | Visibility of System Status | 3 | Status bar + loading states exist, but no progress during analysis |
| 2 | Match System / Real World | 3 | Natural language, slight jargon ("Flesch Reading Ease") |
| 3 | User Control and Freedom | 2 | No undo after accepting suggestions; no way to go back |
| 4 | Consistency and Standards | 3 | Mostly consistent; minor heading style variance |
| 5 | Error Prevention | 2 | No confirmation before destructive actions (clear all memory) |
| 6 | Recognition Rather Than Recall | 3 | Good tab navigation; scores always visible post-analysis |
| 7 | Flexibility and Efficiency | 2 | No keyboard shortcuts, no batch actions on suggestions |
| 8 | Aesthetic and Minimalist Design | 2 | Too many overview cards competing for attention simultaneously |
| 9 | Error Recovery | 2 | No clear error states or retry mechanisms visible |
| 10 | Help and Documentation | 1 | No onboarding, no tooltips, no contextual help |
| **Total** | | **23/40** | **Needs work** |

## Anti-Patterns Verdict

**LLM assessment**: The UI doesn't immediately scream "AI-generated" — it uses a clean system font stack, restrained indigo accent, and sensible tab navigation. However, the Overview tab is a wall of identical cards stacked vertically with the same structure (h3 heading → content → score bar), which creates visual monotony. The `.overview-card h3` uses all-caps + tracked lettering on every section heading, which is the eyebrow/kicker antipattern at scale.

**Deterministic scan** (3 findings):
1. Side-tab accent border (sidepanel.css:510) — border-left-width: 3px on SEO keyword cards.
2. Layout property animation (sidepanel.css:430) — transition: width on score bars causes layout thrash.
3. Em-dash overuse (sidepanel.html) — 9 em-dashes in body text.

## Overall Impression

A functional, competent extension UI that does its job. The bones are solid — clear tab structure, logical information architecture, appropriate color use. But it's flat and monotonous: every piece of information gets equal visual weight, the Overview tab is an undifferentiated scroll of cards, and there's zero personality. It feels like a prototype that was never given a final design pass.

## What's Working

1. Clear tab navigation — Four tabs with logical grouping. Users know where they are.
2. Suggestion diff UI — The inline red/green diff rendering with accept/dismiss actions is well-crafted and immediately usable.
3. Status bar — Simple, unobtrusive server connection indicator.

## Priority Issues

[P1] Visual hierarchy is flat — everything competes equally. Publish Readiness should be the hero. Collapse secondary metrics into compact rows or progressive disclosure.

[P2] Overview tab is information-overloaded for a 360px sidepanel. 7 cards stacked vertically means constant scrolling. Group related scores, use expand/collapse.

[P2] No onboarding or contextual guidance. 7 cards all saying "Analyze to [X]" with no explanation. Replace with a single welcome state.

[P2] All-caps tracked headings on every card. The eyebrow pattern at scale reduces headings to noise. Use sentence-case at 13-14px semibold.

[P3] Destructive actions lack safeguards. "Clear all memory" has no confirmation.

## Persona Red Flags

Jordan (First-Timer): 7 cards all saying "Analyze to [X]" — no explanation of what DraftPilot does. Fact Check and SEO buttons relationship to main Analyze button unclear.

Sam (Busy Writer): Must scroll past multiple cards to find Publish Readiness. No way to pin or reorder metrics. Score bar animations will feel janky.

Alex (Power User): No keyboard shortcuts. No batch accept. No suggestion filtering. No chat commands.

## Minor Observations

- Score bars use transition: width — use transform: scaleX() for 60fps
- .seo-keyword border-left-width: 3px is a detected AI-UI tell
- 9 em-dashes in HTML copy should be reduced
- overflow: hidden on body will clip tooltips/dropdowns
- Tone-pill double-click has no visible affordance
- Chat textarea rows="2" is small; auto-growing would be better
