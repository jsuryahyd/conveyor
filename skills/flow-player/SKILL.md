---
name: flow-player
description: Draw a flow as one self-contained HTML page the reader can play or step through - cards in lanes, numbered arrows, a narration line, Play/Step/All controls. Use for a Conveyor Approach whose flow has an order in time, or when asked to explain or visualise a request path, a domain flow, or a current flow against a proposed one. Also draws a replay: the same cards over time, with card text and arrow labels that change at each step, such as one task through several review loops.
---

# Flow player

A fixed player that draws a flow from one data object. You fill the data; you do not write layout, arrow or player code.

The reader gets Play (then Pause, then Replay), Step, Back, All (the whole flow), a numbered dot for each step, and a narration line. Right and Left arrow keys step and Escape shows all, once the frame has focus. A click on a card highlights its neighbours and dims the rest.

Use it when the order of the steps is the point: a request through services, a domain flow, a current flow against a proposed one. For a picture with no order (a module map, a data model), a plain diagram is enough.

The same file draws two kinds of diagram. Name the kind when you offer one:

- **Flow**: a fixed picture that is revealed arrow by arrow. Each arrow is drawn once and stays. Use it for one pass through a path.
- **Replay**: the same cards over time. At each step a card's text can change and that step's arrows replace the last step's. Use it when the same parts are visited more than once: a task through several review loops, a retry, a state machine in one real run.

## Steps

1. Copy `player.html` (next to this file) to the output path. For a Conveyor Approach that is `approach.html` next to `BRIEF.md`; otherwise a name such as `flow.html` in the same folder.
2. Edit only the `FLOW` object at the top of the `<script>`. Leave the CSS and the code below `FLOW` as they are.
3. Embed it in your reply as `![approach](<absolute path>)`. Conveyor shows an `.html` under its home in a sandboxed frame 480px high, with scripts on and the network off, so add no external load (CDN, font, image, fetch).

## FLOW

```js
const FLOW = {
  title: 'How an order is paid',
  lanes: ['What the customer does', 'What the API does', 'Where it is stored'],
  cards: [
    {id: 'pay', lane: 0, row: 0, title: 'Customer taps Pay', text: '...'},
    {id: 'api', lane: 1, row: 0, kind: 'chg', path: 'services/orders/pay.go', text: '...', ask: 'D1: ...?'},
  ],
  arrows: [{from: 'pay', to: 'api', step: 1, label: 'POST /pay'}],
  steps: ['The customer sends the cart and a card token.'],
}
```

- `lanes`: 2 to 4, left to right. A heading says the point (`What we change`, `Why it fails`), not a bare noun.
- `cards`: `lane` and `row` count from 0. Give `path` for a file (shown in monospace) or `title` for anything else. `kind` is `new`, `chg` (changed), or absent for a reused part. `text` is one short sentence. `ask` puts an open decision on the card it affects.
- `arrows`: `from` and `to` are card ids. `kind` is `write` for a database write (label it `WRITE ...` or `INSERT ...`), `read` for a database read (`READ ...`), `fail` for a failure, absent for any other call or send. `label` is the verb or action the arrow carries. `step` says when the arrow appears; arrows that happen together share a step.
- `steps`: one sentence for each step number, in order. It is the narration the reader sees while the step is shown, so say what happens and why, not the arrow label again.

## Replay

For a replay, leave `arrows` out and make each step an object:

```js
const FLOW = {
  title: 'CV-12: two review loops before merge',
  lanes: ['What the agent does', 'What review says'],
  cards: [
    {id: 'pr', lane: 0, row: 0, title: 'PR #40', text: 'Not opened yet.'},
    {id: 'rev', lane: 1, row: 0, title: 'Review bot', text: 'Nothing to review yet.'},
  ],
  steps: [
    {say: 'Round 1 finds three problems.', cards: {rev: {text: 'Round 1: 3 comments.', kind: 'chg'}}, arrows: [{from: 'rev', to: 'pr', kind: 'fail', label: '3 comments'}]},
    {say: 'Round 2 is clean.', cards: {pr: {text: 'Ready, 2 commits.'}, rev: {text: 'Round 2: approved.', kind: ''}}, arrows: [{from: 'rev', to: 'pr', label: 'approve'}]},
  ],
}
```

- `say`: the sentence for the step.
- `cards`: for each card id, the fields that change at this step (`text`, `title` or `path`, `kind`, `ask`). A card that has a `path` shows it in place of `title`, so change `path` on such a card. A change stays until a later step changes the field again; `kind: ''` or `ask: ''` clears one. A changed card is ringed during its step.
- `arrows`: drawn during this step only, so the same two cards can be joined again later with a new label. No `step` field; the arrow takes its step's number.
- The top-level `cards` are the state before step 1. All shows that state with one plain unlabelled arrow for each direction a step joins two cards.
- A flow may use an object for one step and sentences for the rest, to change a card part way through.
- Keep a card's text about the same length in every step, or the cards move as they grow.

## Make it fit

- At most 3 rows and about 9 cards. The frame is 480px high; more than that scrolls.
- Keep arrows between cards in the same lane or in lanes side by side. An arrow that jumps a lane crosses the cards between.
- At most 2 arrows between the same two cards; they are drawn side by side.
- Keep labels to two or three words. The gap between lanes is about 118px.
- 5 to 8 steps. A longer flow is two flows.

## Check

Open the file in a browser and press Play before you send it. A title that starts with `FLOW error` names an arrow or a step's `cards` entry whose card id does not exist, an arrow whose `step` has no sentence in `steps`, or a step object with no `say`. For a replay, also press Back from the last step: each card must read as it did the first time.
