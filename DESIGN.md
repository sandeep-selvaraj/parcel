---
name: Parcel
description: The self-hosted deploy dashboard drawn as a survey sheet, where every symbol has a key and every deploy is a route.
colors:
  mag: "#b4155f"
  mag-deep: "#8e0d4a"
  mag-wash: "#fbeaf2"
  rail-ink: "#fbe3ee"
  ink: "#1e2430"
  ink-2: "#3a4252"
  mute: "#5a6272"
  line: "#e3e1e6"
  line-strong: "#cfcbd3"
  ground: "#ffffff"
  sheet: "#f7f5f8"
  plate: "#1e2430"
  plate-ink: "#ffffff"
  plate-mute: "#c9cdd6"
  live: "#3f9c4a"
  live-ink: "#2b7335"
  move: "#c77a1e"
  move-ink: "#8a4f0b"
  move-wash: "#f6e3c9"
  fail: "#d6363c"
  fail-ink: "#b4232a"
  fail-wash: "#fde4e4"
  off: "#878d99"
  info: "#1f68a6"
  chart-1: "#b4155f"
  chart-2: "#1f68a6"
  log: "#1a1e27"
  log-ink: "#e4e6ea"
typography:
  headline:
    fontFamily: "Atkinson Hyperlegible Next, ui-sans-serif, system-ui, sans-serif"
    fontSize: "1.5rem"
    fontWeight: 700
    lineHeight: 1.25
  title:
    fontFamily: "Atkinson Hyperlegible Next, ui-sans-serif, system-ui, sans-serif"
    fontSize: "1.25rem"
    fontWeight: 700
    lineHeight: 1.3
  entry:
    fontFamily: "Atkinson Hyperlegible Next, ui-sans-serif, system-ui, sans-serif"
    fontSize: "1.0625rem"
    fontWeight: 700
    lineHeight: 1.4
  body:
    fontFamily: "Atkinson Hyperlegible Next, ui-sans-serif, system-ui, sans-serif"
    fontSize: "0.9375rem"
    fontWeight: 400
    lineHeight: 1.5
  body-sm:
    fontFamily: "Atkinson Hyperlegible Next, ui-sans-serif, system-ui, sans-serif"
    fontSize: "0.875rem"
    fontWeight: 400
    lineHeight: 1.45
  control:
    fontFamily: "Atkinson Hyperlegible Next, ui-sans-serif, system-ui, sans-serif"
    fontSize: "0.875rem"
    fontWeight: 600
    lineHeight: 1.45
  label:
    fontFamily: "Atkinson Hyperlegible Next, ui-sans-serif, system-ui, sans-serif"
    fontSize: "0.8125rem"
    fontWeight: 700
    lineHeight: 1.4
    letterSpacing: "0.06em"
  caption:
    fontFamily: "Atkinson Hyperlegible Next, ui-sans-serif, system-ui, sans-serif"
    fontSize: "0.8125rem"
    fontWeight: 400
    lineHeight: 1.4
  mono:
    fontFamily: "Atkinson Hyperlegible Mono, ui-monospace, monospace"
    fontSize: "0.8125rem"
    fontWeight: 400
    lineHeight: 1.625
rounded:
  bar: "2px"
  sm: "6px"
  md: "8px"
  lg: "10px"
  full: "9999px"
spacing:
  xs: "6px"
  sm: "8px"
  md: "12px"
  lg: "16px"
  xl: "20px"
  2xl: "24px"
  3xl: "32px"
components:
  button-primary:
    backgroundColor: "{colors.mag}"
    textColor: "#ffffff"
    typography: "{typography.control}"
    rounded: "{rounded.md}"
    padding: "8px 14px"
  button-primary-hover:
    backgroundColor: "{colors.mag-deep}"
  button-secondary:
    backgroundColor: "{colors.ground}"
    textColor: "{colors.ink}"
    typography: "{typography.control}"
    rounded: "{rounded.md}"
    padding: "8px 14px"
  button-quiet:
    textColor: "{colors.ink-2}"
    typography: "{typography.control}"
    rounded: "{rounded.md}"
    padding: "8px 8px"
  button-quiet-hover:
    backgroundColor: "{colors.sheet}"
    textColor: "{colors.ink}"
  button-danger:
    backgroundColor: "{colors.ground}"
    textColor: "{colors.fail-ink}"
    typography: "{typography.control}"
    rounded: "{rounded.md}"
    padding: "8px 14px"
  button-onplate:
    textColor: "{colors.plate-ink}"
    typography: "{typography.control}"
    rounded: "{rounded.md}"
    padding: "8px 14px"
  button-onplate-primary:
    backgroundColor: "{colors.plate-ink}"
    textColor: "{colors.plate}"
    typography: "{typography.control}"
    rounded: "{rounded.md}"
    padding: "8px 14px"
  input-field:
    backgroundColor: "{colors.ground}"
    textColor: "{colors.ink}"
    typography: "{typography.body-sm}"
    rounded: "{rounded.md}"
    padding: "8px 12px"
  input-field-disabled:
    backgroundColor: "{colors.sheet}"
    textColor: "{colors.mute}"
  panel:
    backgroundColor: "{colors.ground}"
    rounded: "{rounded.lg}"
    padding: "16px 20px"
  plate:
    backgroundColor: "{colors.plate}"
    textColor: "{colors.plate-ink}"
    rounded: "{rounded.lg}"
    padding: "16px 20px"
  nav-rail:
    backgroundColor: "{colors.mag}"
    textColor: "{colors.rail-ink}"
    width: "232px"
  nav-link-active:
    backgroundColor: "#ffffff"
    textColor: "{colors.mag-deep}"
    rounded: "7px"
    padding: "9px 12px"
  tab-active:
    textColor: "{colors.ink}"
    typography: "{typography.control}"
    padding: "10px 12px"
  status-mark:
    width: "34px"
    height: "4px"
  status-mark-small:
    width: "22px"
    height: "3px"
  capacity-bar:
    backgroundColor: "{colors.sheet}"
    rounded: "{rounded.bar}"
    height: "10px"
  log-block:
    backgroundColor: "{colors.log}"
    textColor: "{colors.log-ink}"
    typography: "{typography.mono}"
    rounded: "{rounded.lg}"
    padding: "12px 16px"
  toast:
    backgroundColor: "{colors.plate}"
    textColor: "{colors.plate-ink}"
    typography: "{typography.body-sm}"
    rounded: "{rounded.lg}"
    padding: "12px 16px"
---

# Design System: Parcel

## Overview

**Creative North Star: "The Survey Sheet"**

The Parcel dashboard is drawn like an Ordnance Survey walking map. A magenta cover rail holds the navigation, the working area is white map ground ruled with fine grid lines, and every status is a line form explained by a Key: solid for live, dashed for on the way, broken for failed, dotted for stopped. A deploy is a route with waypoints (Queued, Building, Starting, Live) and a "You are here" marker. The world rejects the grey sidebar-and-cards hosting dashboard where status is a coloured dot and nothing else.

Density is operational but calm: one readable family, 15px body, bordered flat surfaces, and a single reversed ink plate that ranks what needs the user above everything else. The audience includes people who have never used a terminal, so every symbol carries plain words beside it and every number sits against its limit. The world is built for a small machine: one font family in three weights plus a mono, about 30 KB of gzipped script, no inline styles or scripts, and light and dark schemes driven by the operating system's preference.

**Key Characteristics:**
- Magenta cover rail on the left (a wrapping top band on phones); white map ground; ink text.
- Status is a line form plus a word, never colour alone; status hues are reserved for deploy and service states.
- One reversed "Needs you" plate per screen, carrying the next action.
- Deploy progress is a route with waypoints and a you-are-here marker.
- Capacity is a fixed-length bar with the limit drawn as a hard tick at its end.
- Flat, hairline-bordered surfaces; shadow only on things that float (toasts, dialogs).
- Atkinson Hyperlegible Next throughout; Atkinson Hyperlegible Mono only for identifiers, variables, commands and logs.

## Colors

A map printer's palette: one saturated magenta for the cover and the hand on the controls, cool ink on white, and four survey hues spent only on status. Every token has a dark-scheme value (applied through `prefers-color-scheme`; see the sidecar) where ground and ink swap and the plate turns pale.

### Primary
- **Cover Magenta** (mag): the navigation rail, the primary button, the active tab underline, the focus ring, the text caret, the capacity fill and chart series 1. It means "Parcel's own furniture and your next action", nothing about health.
- **Deep Cover Magenta** (mag-deep): primary button hover and the text of the active rail link on its white pill.
- **Magenta Wash** (mag-wash): text selection, the selected source card in New project, and the one-time token reveal panel.
- **Rail Blush** (rail-ink): inactive link and footnote text on the magenta rail.

### Secondary
- **Waymark Blue** (info): links and external addresses ("All apps", "Details", app URLs), underlined where they sit in running text. Also chart series 2 in light mode (chart-2 lifts separately in dark).

### Tertiary (status survey hues)
- **Footpath Green** (live) / **Deep Footpath Green** (live-ink): live and running. The plain hue draws marks, done route segments and reached waypoints; the -ink variant is for status words.
- **Way Amber** (move) / **Deep Way Amber** (move-ink) / **Amber Wash** (move-wash): queued, building, starting, creating. The wash is the halo behind the you-are-here waypoint.
- **Break Red** (fail) / **Deep Break Red** (fail-ink) / **Red Wash** (fail-wash): failed. fail-ink is also the danger button text, the error toast and the destructive confirm button.
- **Unreached Grey** (off): stopped, replaced, cancelled, and unreached route stops.

### Neutral
- **Survey Ink** (ink): primary text and the capacity limit tick.
- **Secondary Ink** (ink-2): supporting text, quiet buttons, chart value labels and the dashed reference line.
- **Contour Grey** (mute): sentences under names, timestamps, section labels, table headers, hints, placeholders.
- **Grid Line** (line) and **Strong Grid Line** (line-strong): hairline borders on panels, tables, rows and tabs; the stronger one for control borders and the empty-state dashed frame.
- **Map White** (ground): the working surface and panel fill.
- **Sheet Tint** (sheet): table header bands, hover rows, disabled fields, skeletons, capacity track, inline code.
- **Plate Ink** (plate), **Plate Text** (plate-ink), **Plate Muted** (plate-mute): the reversed "Needs you" plate and neutral toasts.
- **Log Night** (log) and **Log Paper** (log-ink): build-log and command blocks, dark in both schemes.

### Named Rules
**The Line Form Rule.** Status is drawn as a line form and named in words: solid is live, dashed is on the way, broken is failed, dotted is stopped. A hue never carries status alone, and one symbol set serves every size.

**The Reserved Survey Hues Rule.** Green, amber, red and the unreached grey mean deploy and service states and nothing else. A nearly full disk keeps its magenta fill and says "getting full" or "nearly out of room" in words.

**The Magenta Owns Navigation Rule.** Magenta marks Parcel's furniture and the next action (rail, primary button, focus, active tab, selection). Links are Waymark Blue.

## Typography

**Body Font:** Atkinson Hyperlegible Next (with ui-sans-serif, system-ui, sans-serif), weights 400, 600, 700
**Label/Mono Font:** Atkinson Hyperlegible Mono (with ui-monospace, monospace), weight 400

**Character:** One legibility-first family for everything a person reads, chosen for an audience that includes non-developers; hierarchy comes from weight and a tight size ramp, not a second face. Mono appears only where exact characters matter.

### Hierarchy
- **Headline** (700, 1.5rem, 1.25): the page title in the top bar; one per screen.
- **Title** (700, 1.25rem, 1.3): dialog titles.
- **Entry** (700, 1.0625rem, 1.4): map-key entries (app names in rows and route cards) and the plate's message.
- **Body** (400, 0.9375rem, 1.5): default text; panel headings use it at 700. Prose blocks cap at 60 to 75ch.
- **Body small** (400, 0.875rem, 1.45): table cells, secondary sentences, hints, inputs.
- **Control** (600, 0.875rem): buttons, tabs, field labels, rail links, inline actions.
- **Label** (700, 0.8125rem, 0.06em, uppercase, Contour Grey): section headings and fieldset legends. Table headers use the same treatment at 600 and 0.05em.
- **Caption** (400, 0.8125rem, 1.4): timestamps, field hints, capacity warnings (at 600).
- **Mono** (400, 0.8125rem, 1.625 in logs): deployment IDs, env keys and values, commands, audit actions, build and runtime logs.

### Named Rules
**The One Family Rule.** Atkinson Hyperlegible Next sets every word a person reads; mono is for strings a person might copy, never for decoration or headings.

**The Tabular Figures Rule.** Tables and capacity readouts use tabular numerals so columns of sizes and times align.

## Layout

The shell is a two-column grid from 1024px: a sticky 232px magenta rail at full viewport height (wordmark, five links, signed-in user and Sign out at the foot), and a main column with a top bar (page title, the Finder search at 22.5rem, New project) over content padded 32px horizontally and 24px vertically. Below 1024px the rail becomes a top band: wordmark and Sign out on the first line, the five links wrapping onto a second row; content padding drops to 20px. The product is mostly used on desktop; phones get a working quick look.

The Overview is a main column plus a 22.5rem right aside from 1280px (Key, This server, Databases), stacked below that. Detail pages cap at roughly 64 to 72rem (max-w-5xl / 6xl); forms at 48 to 56rem, with paired fields splitting into two columns from 640px. App rows are a map-key grid: a 44px symbol column, name and sentence, address, and a 10rem right-aligned time column on wider screens.

Spacing follows a 4px base: 6px inside fields and key lists, 8px between buttons, 12px between stacked panels and rows, 16 by 20px inside panels and the plate, 24px between major blocks, and 32px above each section heading.

## Elevation & Depth

The sheet is flat. Panels, tables, rows and the plate sit on the ground with a 1px hairline border and no shadow; rank comes from the reversed plate and from tonal bands (Sheet Tint), not from lift. Shadows exist only on things that float above the page.

### Shadow Vocabulary
- **Toast float** (`box-shadow: 0 6px 24px rgb(20 22 28 / 0.22)`): bottom-right notifications.
- **Dialog float** (`box-shadow: 0 18px 48px rgb(20 22 28 / 0.3)`): the native confirmation dialog, over a `rgb(20 22 28 / 0.45)` backdrop.

### Named Rules
**The Flat Sheet Rule.** Anything that lives on the page is flat and bordered; only toasts and dialogs cast a shadow.

**The One Plate Rule.** A screen carries at most one reversed ink plate, and it holds what needs the user with the next action on it. Further items list in a bordered strip joined beneath it.

## Shapes

Gently rounded and consistent: controls at 8px (md), panels, tables, the plate, logs, toasts and dialogs at 10px (lg), inline code at 6px (sm). Rail links use a 7px pill so they nest inside the rail. The capacity bar is nearly square (2px) so it reads as a measured length, and route waypoints are full circles with a 3px ring. Borders are 1px hairlines; 2px borders mark a choice (selected source card, token reveal) and 3px underlines mark the active tab. Status marks are pure CSS line segments (34px long and 4px thick, 22px by 3px when small), never glyphs or icon fonts.

## Logo and Mascot

Parcel's mascot is **Parcelus**: a classical marble bust whose head is a taped cardboard box, with cartoon eyes and a small smile. It is drawn like an old engraving (hatching and cross-hatching on a ruled grey ground) inside a rounded tile, with Cover Magenta used once, for the tape. The joke is the point: a monument to shipping things. It is an original character; never swap in a real person's likeness.

- **Full mascot** (`docs/brand/parcelus.svg`, served as `/parcelus.svg`): the sign-in panel, the first-run "No apps yet" state. Use it at 96px or larger; below that the engraving turns to noise.
- **Wordmark lockup** (`docs/brand/parcelus-wordmark.svg`): the full mascot above "Parcel" in Atkinson Hyperlegible Next 700, as outlines so it renders without the font. The README's title. The letters switch from ink to light grey under `prefers-color-scheme: dark`.
- **Mark** (`BrandMark` in `web/src/app/ui.tsx`): the box head as a solid one-colour glyph in `currentColor`. Faces are split by gaps, not outlines (front solid, lid 72%, side 45%), and the tape and eyes are cut out, so the background shows through and it sits on magenta, paper or ink alike. Used in the rail and the sign-in header beside the "Parcel" wordmark in Atkinson Hyperlegible Next 700.
- **App icon and favicon** (`docs/brand/parcelus-icon.svg`, `web/public/favicon.svg`): the same glyph in white on a magenta tile. Holds up at 16px.

The mascot appears in welcoming, low-stakes moments only. It never decorates errors, the "Needs you" plate or anything about lost data.

## Components

### Buttons
Plain, confident, never decorated.
- **Shape:** gently rounded (8px), 8 by 14px padding, Control type, 150ms colour transition.
- **Primary:** Cover Magenta with white text, deepening on hover. One per region; New project in the top bar is the standing one.
- **Secondary:** Map White with a Strong Grid Line border; the border darkens to Contour Grey on hover. The default kind.
- **Quiet:** no border, Secondary Ink, Sheet Tint on hover; for row actions such as Roll back.
- **Danger:** secondary shape with Deep Break Red text, border turning Break Red on hover. Destructive confirms in the dialog are solid Deep Break Red with white text.
- **On plate:** outlined in Plate Muted, or solid Plate Text with Plate Ink text for the plate's main action.
- **Focus / busy:** a 2px magenta outline offset 2px; async buttons disable themselves and can swap to busy text ("Starting…"); disabled is 50% opacity.

### Cards / Containers
- **Panel:** Map White, 1px Grid Line border, 10px corners, 16 by 20px padding, an optional bold Body heading with actions pushed right.
- **Plate:** Plate Ink fill, Plate Text, a full-size broken status mark at its left, the message as an Entry heading, a Plate Muted explanation, actions at the right. Its section label sits above it.
- **Empty state:** dashed Strong Grid Line frame, centred bold title, a muted sentence of at most 60ch and one action.
- **Error box:** Red Wash fill, Break Red border, Deep Break Red text, "Couldn't load this page" plus a Try again button.

### Inputs / Fields
- **Style:** 1px Strong Grid Line border, 8px corners, Map White fill, 8 by 12px padding, Body small type, magenta caret.
- **Hover / Focus:** border darkens to Contour Grey on hover; focus draws a 2px magenta outline with a magenta border.
- **Error / Disabled:** `:user-invalid` turns the border Break Red; disabled fills with Sheet Tint and mutes the text.
- **Field:** a Control-weight label above, a Caption hint below in Contour Grey. Technical values (build commands, env names) switch the input to mono.

### Navigation
- **Rail:** Cover Magenta. Links are Control weight in Rail Blush, brightening to white on a translucent white wash on hover; the current page is a white 7px pill with Deep Cover Magenta text. Phone layout wraps the links onto a second row.
- **Tabs:** a row of Control-weight links over a Grid Line rule; the active tab gets a 3px magenta underline and ink text, the rest are Contour Grey.
- **Finder:** a search field in the top bar backed by a native datalist of apps, databases and settings.

### Status Mark and Key (signature)
The status mark is a short horizontal line in the state's hue and form: solid Footpath Green, dashed Way Amber, a broken Break Red segment with a gap at its centre, dotted Unreached Grey. It appears at full size in app rows and the plate, small inside status words and lists. The Key panel lists all four with plain words ("Live: running and reachable", "On the way: building or starting", "Failed: needs a look", "Stopped or replaced"). A mark without nearby words gets an accessible label.

### Route Line (signature)
A four-stop route (Queued, Building, Starting, Live) on a four-column grid. Segments behind you are solid green, ahead dashed amber. Reached stops are filled green circles, the current stop is a ring on ground with an amber wash halo, bold name and "You are here". A failed deploy breaks after Queued in dashed red, leaves the rest dotted grey, and ends on "Didn't go live" in Deep Break Red. A compact variant drops the halo and uses Caption type.

### Capacity
Label and "used of total" (tabular, muted) over a 10px Sheet Tint track with a Grid Line border and 2px corners, filled with Cover Magenta and closed by a 2px ink limit tick that overhangs the track. From 70% full a Caption-weight 600 line says "N% full, getting full", from 85% "nearly out of room". Exposed as a meter.

### Charts
Hand-drawn SVG line charts. Series 1 is solid Cover Magenta (chart-1), series 2 dashed `6 4` Waymark Blue (chart-2) with butt caps; both pairs were checked for distinguishability in light and dark. Legends repeat each series' line form; a limit is a dashed `4 4` Secondary Ink reference line with its label. Gridlines are Grid Line hairlines, axis text 13px Contour Grey. Hovering shows a muted crosshair and ringed points; a data table accompanies the chart. Range switchers are small segmented buttons, the current one solid ink.

### Logs and Code
Build and runtime logs sit in a Log Night block (Log Paper text, mono at 0.8125rem, relaxed leading, 10px corners, capped at 60vh and scrolling). Commands use the same block at 8px corners. Inline code is mono at 0.85em on Sheet Tint with 6px corners.

### Toasts and Confirmations
Toasts are Plate Ink with Plate Text (Deep Break Red with white for errors), bottom-right, Toast float shadow, polite live region. Confirmations use the native dialog: up to 30rem wide, 24px padding, Title heading, body in Secondary Ink, Cancel (secondary) and the confirm button (primary, or destructive red); destroying data requires typing the name.

## Do's and Don'ts

### Do:
- **Do** pair every status hue with its line form and a plain word: solid live, dashed on the way, broken failed, dotted stopped.
- **Do** keep green, amber, red and the unreached grey for deploy and service states; warn about capacity in words over a magenta fill.
- **Do** put what needs the user on the single reversed plate, with the next action as its primary button.
- **Do** draw any multi-step progress as the route line with a "You are here" marker.
- **Do** draw any usage against its limit with the capacity bar and its ink limit tick.
- **Do** set every reading surface in Atkinson Hyperlegible Next; switch to mono only for strings a person might copy.
- **Do** keep surfaces flat with 1px Grid Line borders, 8px controls and 10px containers.
- **Do** define every new colour as a token in both light and dark schemes, and meet WCAG 2.2 AA contrast for text in both.
- **Do** ship all styling through the stylesheet and classes; runtime values (bar widths, stagger delays) are set through the DOM, never as inline style attributes, so the strict CSP check passes.
- **Do** keep chart series 2 dashed so series stay distinct without colour.

### Don't:
- **Don't** show status as a coloured dot, badge or tint alone.
- **Don't** use status hues for decoration, branding, capacity fills or chart series.
- **Don't** add a second reversed plate, or reverse a panel for emphasis.
- **Don't** give panels, rows or tables a shadow; elevation is for toasts and dialogs only.
- **Don't** introduce a second display or text family, icon fonts, or glyph icons where a line form or a word will do.
- **Don't** use magenta for links; links are Waymark Blue.
- **Don't** add inline `<script>`, `<style>`, `style=""` attributes or inline event handlers; the build fails on them.
- **Don't** add a client dependency that pushes the gzipped script far past its current ~30 KB; the dashboard must stay comfortable on a Raspberry Pi.
