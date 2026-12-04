---
# gstack: design-md-format=spec
name: KubeTTY
description: Quiet graphite workbench around a darker terminal; color appears only when something needs you.
colors:
  terminal: "#0B0E10"
  background: "#101316"
  surface: "#1C2227"
  surface-raised: "#252C32"
  separator: "#2E363D"
  input-border: "#66717B"
  text: "#E7EAEB"
  text-muted: "#A5AFB6"
  selection: "#86BEF4"
  focus: "#B9DBFF"
  warning: "#F0C574"
  on-warning: "#241C10"
  danger: "#A82E26"
  on-danger: "#F7F3E8"
  danger-text: "#FF9B91"
  success: "#7BD88F"
typography:
  display:
    fontFamily: Barlow Semi Condensed
    fontWeight: 600
    fontSize: 1.75rem
    lineHeight: 1.15
    letterSpacing: 0em
  body:
    fontFamily: IBM Plex Sans
    fontWeight: 400
    fontSize: 1rem
    lineHeight: 1.5
  ui:
    fontFamily: IBM Plex Sans
    fontWeight: 500
    fontSize: 0.875rem
    lineHeight: 1.43
  label:
    fontFamily: IBM Plex Sans
    fontWeight: 400
    fontSize: 0.8125rem
    lineHeight: 1.38
  mono:
    fontFamily: JetBrains Mono
    fontWeight: 400
    fontSize: 0.875rem
    lineHeight: 1.43
    fontFeature: tnum
rounded:
  sm: 4px
  md: 6px
spacing:
  xs: 4px
  sm: 8px
  md: 12px
  lg: 16px
  xl: 24px
  2xl: 32px
  3xl: 48px
components:
  button:
    backgroundColor: "{colors.surface-raised}"
    textColor: "{colors.text}"
    borderColor: "{colors.separator}"
    rounded: "{rounded.sm}"
  button-default:
    backgroundColor: "{colors.text}"
    textColor: "{colors.background}"
    rounded: "{rounded.sm}"
  button-danger:
    backgroundColor: "{colors.danger}"
    textColor: "{colors.on-danger}"
    rounded: "{rounded.sm}"
  input:
    backgroundColor: "{colors.terminal}"
    borderColor: "{colors.input-border}"
    textColor: "{colors.text}"
    rounded: "{rounded.sm}"
  restart-bar:
    backgroundColor: "{colors.warning}"
    textColor: "{colors.on-warning}"
  restart-bar-final:
    backgroundColor: "{colors.danger}"
    textColor: "{colors.on-danger}"
  popover:
    backgroundColor: "{colors.surface}"
    borderColor: "{colors.separator}"
    rounded: "{rounded.md}"
  dialog:
    backgroundColor: "{colors.surface}"
    borderColor: "{colors.separator}"
    rounded: "{rounded.md}"
  tab-active:
    textColor: "{colors.text}"
    borderColor: "{colors.selection}"
---

# KubeTTY

## Overview

**Creative North Star:** a quiet graphite workbench. The terminal is the darkest field with the brightest text, and color shows up only when something needs you.
**Product context:** an internal, pre-production SupportTools tool that gives a small team browser terminals, and a CLI for SSH and AI agents, into Kubernetes project pods.
**Mode per surface:** Operate on every surface: workspace, /device, User Profile, admin project detail. There are no Persuade or Read surfaces.
**Reference sites:** none; research was declined.
**Key characteristics:**
- The terminal reads first. Chrome is one step lighter and stays quiet.
- No brand accent. Blue marks only selection and keyboard focus.
- Amber and red are the only filled colors, and both mean act now.
- Rows and tables, never cards.

## Colors

**Strategy:** Restrained, state-only. Neutrals plus four state colors. No color is decorative.
**Light or dark:** dark. People run long sessions next to editors and other terminal apps, and terminal output is the subject of the screen. There is no light theme.

The neutrals step up from `terminal` (the deepest well) to `background` (page and chrome base), `surface` (tab bar, status line, popovers, dialogs) and `surface-raised` (buttons, hovered rows). Hierarchy comes from these steps and from 1px `separator` lines, not shadows. `input-border` is the only line strong enough to mark a control (3.2:1 on `surface`).

`selection` marks the active tab (2px underline) and the pane with keyboard input. `focus` is the 2px focus ring with a 2px offset on every control. Neither is used for buttons, links or decoration.

`warning` fills the restart bar. In the last 10 minutes the bar switches to `danger`, with the same text. `danger` is the only fill for destructive actions: restart, revoke. `danger-text` is for inline errors. `success` is for short confirmations such as "matches this browser".

Checked contrast:

| Pair | Ratio |
|---|---|
| `text` on `background` | 15.4:1 |
| `text-muted` on `background` | 8.3:1 |
| `text-muted` on `surface-raised` | 6.3:1 |
| `on-warning` on `warning` | 10.4:1 |
| `on-danger` on `danger` | 6.1:1 |
| `danger-text` on `surface` | 7.9:1 |
| `success` on `surface` | 9.2:1 |

## Typography

There are three OFL families, verified on Google Fonts 2026-12-04. Self-host them as WOFF2 in `web/public/fonts` with `@font-face` and `font-display: swap`; the app makes no runtime calls to Google. Today `web/index.html` loads no fonts, so this is also the first time the named faces actually render.

- **Display, Barlow Semi Condensed 600:** screen and dialog titles only, 22-36px. Its narrow width fits long project names. Never use it for body text or buttons.
- **Body and UI, IBM Plex Sans 400/500:** 16px body on /device, dialogs and User Profile; 14px for tables, tabs and buttons; 13px for status-line labels. Sentence case everywhere. IBM Plex Sans is on the overused-as-display list; it is used here only as body and UI on Operate surfaces, which the rule allows.
- **Mono, JetBrains Mono 400/600:** the terminal (14px), device codes (28px, 600, 0.12em tracking), IPs, timestamps and versions. Always use tabular figures. This is the face the terminal already uses.

## Layout

- Workspace: tab bar 40px, then an optional restart bar (40px min, takes layout space), the terminal, and a 28px status line per pane.
- /device: one left-aligned column, max 32rem, 16px side padding, 32px top padding on desktop and 24px on phones.
- Admin and profile: one left edge per surface. Settings are rows with the name and description on the left and the control on the right.
- Spacing comes from the 4px scale. Chrome is compact (8-12px inside rows); /device and dialogs are comfortable (16-24px).

## Elevation & Depth

Surfaces are flat. Only popovers and dialogs float, with `0 8px 24px rgba(0,0,0,.45), 0 1px 2px rgba(0,0,0,.4)` and a 1px `separator` border. No glows, halos or zero-offset colored shadows. A dialog's backdrop is `rgba(0,0,0,.55)`.

## Shapes

`rounded.sm` (4px) is for buttons, inputs and chips; `rounded.md` (6px) is for popovers and dialogs. No pills except the 24px switch track. A nested element's radius is the outer radius minus the gap.

## Components

- **Buttons:**
  - `button` is the default plate. `button-default` (light fill) marks the single default action of a screen, such as Continue on /device step 1. `button-danger` is for destructive actions only.
  - /device step 2 uses two plain `button`s of the same size for Deny and Approve.
  - Hover lightens the plate one step. Disabled is 50% opacity. Focus shows the 2px `focus` ring.
  - Touch targets are at least 44px on /device; 36px elsewhere.
- **Inputs:** `terminal` background, `input-border`, 4px radius, a visible label above, errors below in `danger-text` tied with aria-describedby. The code input is JetBrains Mono 28/600, uppercase.
- **Restart bar:** full width, above the terminal. `restart-bar` until 10 minutes remain, then `restart-bar-final`. It has a labeled Collapse button, no dismiss and no animation. Its role is status, and it is announced once on appear and once at "Restarting…".
- **"N connected":** a text button in the status line that opens a `popover` table (User, Client, Since), with Escape closing it and focus returning to the button.
- **Dialogs:** role alertdialog, Barlow title of 22px, Cancel focused, the destructive action on the right in `button-danger`.
- **Tables:** 12px column headers in `text-muted`, 14px rows, 1px separators, no zebra stripes. Past rows (revoked or expired devices) are `text-muted` with the name struck through and a state label.

## Do's and Don'ts

- Do keep the terminal the darkest and highest-contrast field on screen.
- Do use amber or red only when the user has to act, and say what to do in the text.
- Do put exact facts (IPs, times, codes) in JetBrains Mono with tabular figures.
- Do give every state a written message: loading, empty, error, unknown. Never show 0 for unknown.
- Don't use blue for buttons, links or decoration; it means selection and focus only.
- Don't use cards, nested cards, colored side borders, stripes or hatching to signal state.
- Don't animate countdowns or status changes; text updates in place.
- Don't use Barlow Semi Condensed for anything but titles.

## Motion

- **Approach:** minimal-functional. Respect prefers-reduced-motion.
- **Easing:** ease-out `cubic-bezier(0.16, 1, 0.3, 1)` to enter and exit, ease-in-out `cubic-bezier(0.65, 0, 0.35, 1)` to move, `linear` if constant. Never ease-in on UI.
- **Duration:** 120ms hover and press, 180ms popover, 240ms dialog.
- **The one authored moment:** none by design. The terminal is the moment; the UI never moves to get attention.

## Decisions Log
| Date | Decision | Rationale |
|------|----------|-----------|
| 2026-12-04 | Initial design system created | Created by /design-consultation from the KubeTTY product context, the design review (DR1-DR14) and two independent proposals (Codex, Claude subagent); no competitive research |
| 2026-12-04 | Lives in docs/design-system.md | DESIGN.md is the architecture document (DR14) |
| 2026-12-04 | No brand accent; amber to red restart bar in the last 10 minutes | Q2 risks approved; memorable thing: "It stays out of the way, and speaks up when it matters." |
