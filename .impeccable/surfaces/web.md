---
version: 1
slug: "web"
primary_target: "web"
related_targets: ["internal/web"]
---

# Parcel dashboard

Scope: the whole authenticated web dashboard (Overview, Apps, App detail tabs, Deployment, Databases, Database detail, Server, New project, Sign in). Mode: Operate. Desktop first; usable on a phone for a quick look.

Audience and job: everyone deploying on a Parcel server, including non-developers. Home is an overview of everything with what's broken or building on top. Avoid: too technical, too generic, too playful.

Constraints: Astro (static output) + Tailwind, embedded in the Go binary; strict CSP (no inline scripts or styles); talks only to /api/v1 and its SSE streams; light enough for a Raspberry Pi.

## Direction contract

THESIS: The server as a well-mapped place: everything has a spot, a key explains every symbol, and a deploy is a route you can follow. Refuses the grey sidebar-and-cards hosting dashboard with colour-only status dots.

OWN-WORLD: Ordnance Survey walking-map world. Magenta cover rail (#B4155F) owns navigation; white map ground; ink #1E2430. Live green #3F9C4A, on-the-way amber #C77A1E, failed red #D6363C, info/link blue #2F7FC1. Atkinson Hyperlegible Next, one family; mono only for IDs and log text. Status symbols are line forms: solid (live), dashed (on the way), broken (failed), dotted (stopped). A Key panel explains them in plain words. Capacity drawn as fixed lengths with the limit marked.

STORY: A visitor opens the dashboard, sees at once whether anything needs them, follows any deploy along its route, and finds every app, database and server fact with a plain sentence about its state and the next action beside it.

FIRST VIEWPORT: Magenta rail left (Parcel, Overview, Apps, Databases, Server, People; signed-in user at the foot). Top bar: page title, search, primary New project. Main column: one reversed ink "Needs you" plate with the next actions, then "On the way" route lines (Queued, Building, Starting, Live with a you-are-here marker), then the Apps list where each row is a map-key entry: symbol, name, one plain sentence, address, when. Right column: Key, This server (capacity bars), Databases.

FORM: Survey Sheet, candidate 7 of 7 on the grounded list, assigned by the roll. seed:ad57440002d6cf90. Raises: one reversed plate for rank (timetable slides); fixed furniture per app (character catalog); status by line form, never colour alone (emission-line rail); capacity against its limit (cassette j-card); one symbol set at every size (bitmap specimen). Signature move: deploy progress drawn as a route with waypoints and a you-are-here marker.

FINISH: unreviewed and undocumented is unfinished; this build ends with the finish review, the verdict, DESIGN.md, and every shipping raster carrying its provenance
