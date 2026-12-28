# Proposal: calendar events and invitations

Related: #949 (request), #1077 (read-only CalDAV calendars, open).

## Starting point

#1077 is a great first step: it reads calendars over CalDAV and never writes
back. It does not create events, answer invitations or read Outlook / Exchange
calendars.

## Proposed follow-ups

Each one can be its own ticket, after #1077.

1. **Invitations in mail**: show a `text/calendar` part as an event card in the
   reader, with accept / decline / maybe.
2. **Creating and editing events**, including "create an event from this email".
3. **Outlook / Exchange calendars**, not only CalDAV.
4. **Calendar tools for Wit and `godwit mcp`**, so assistants can list and
   propose events.

## To settle before building

- Answering an invitation and writing an event are egress. They need the same
  approval as sending (`AGENTS.md`, ADR 0003).
- Wit and `godwit mcp` should only propose events. The user confirms them.
