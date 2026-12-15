# How it works

The short version is on the [front page](../README.md). This page has the pictures: what the parts are, how a login goes, how an assistant reads something and who decides what. Diagrams for developers are in [diagrams.md](diagrams.md).

## The big picture

A login is always a login **to one portal**. The state login service is shared, but it does not hand out one pass for everything: every portal asks for its own confirmation on your phone and gives its own session. So you connect the portals you want one by one, and each stays connected on its own.

```mermaid
flowchart LR
    you["You<br/>phone with Smart-ID"]
    ai["Your AI assistants"]
    broker["tara-broker<br/>runs on your own computer"]
    portals["State portals"]
    you -- "log in to each portal<br/>you want to connect" --> broker
    ai -- "ask a question" --> broker
    broker -- "reads your data" --> portals
    broker -- "answer" --> ai
```

## The core and the plugins

This repository has two kinds of parts.

- **The core** knows nothing about any particular portal. It does the things that are the same everywhere: logging in through the state login service, keeping the session alive, remembering who you may act for, deciding which assistant may read what, and writing the log.
- **A plugin** knows one portal: which pages to read there and how to turn them into short, useful answers. Each portal of a ministry or an agency is its own plugin, with its own page.

```mermaid
flowchart TB
    ai["AI assistants"]
    subgraph core["Core"]
        login["Login and session keeping"]
        access["Keys, permissions, log"]
    end
    subgraph plugins["Plugins: one per portal"]
        health["Health portal"]
        tax["Tax office (planned)"]
        more["..."]
    end
    ai --> access
    access --> health
    access --> tax
    health --> login
    tax --> login
    login --> portals["State portals"]
```

| Plugin | Portal | State | Page |
| --- | --- | --- | --- |
| `health` | Terviseportaal, `minu.terviseportaal.ee` | works | [services/health](../services/health/README.md) |
| `emta` | e-MTA, the tax office | planned | — |

How a plugin and the core talk to each other, and how to add a portal: [service-contract.md](service-contract.md).

## What the core does

- **Logs you in to one portal at a time.** You choose a portal and confirm on your phone; that connects this portal and no other.
- **Keeps you logged in.** A portal session normally ends after some minutes. The core quietly extends each one, so you do not reach for your phone every time.
- **Gives assistants one simple way to ask.** An assistant sees which portals are connected and what can be read there, and asks; the answer is the useful part, not the whole page.
- **Knows who you may act for.** If a portal lets you see other people's data — your children's, for example — an assistant can be allowed to read for one of them, for you, or for several. You decide.

## Three commands, however many portals

An assistant talking to tara-broker sees **three commands**, and that number does not grow when portals are added:

| Command | What it answers |
| --- | --- |
| `list_services` | which portals are connected, and for whom this assistant may read |
| `describe_service` | what can be read on one portal: the plugin's own commands, with their arguments |
| `call` | run one of those commands, optionally for another person |

Everything specific to a portal is exported by its plugin and reached through `call`. The core does not list, name or know those commands; it only passes them on. Ten portals with twenty commands each are still three commands to the assistant, and it looks up the details only for the portal it needs.

```mermaid
sequenceDiagram
    participant A as AI assistant
    participant C as Core
    participant H as health plugin
    A->>C: list_services
    C-->>A: health (connected)
    A->>C: describe_service health
    C->>H: which commands do you export?
    C-->>A: appointments, prescriptions, ...
    A->>C: call health / appointments
    C->>H: run it
    H-->>C: result
    C-->>A: result
```

The owner's side is just as small: a web page to set a password, connect portals and hand out keys, and four commands in the terminal — `run`, `admin set-password`, `agents install`, `version`.

## How logging in works

The whole e-state uses one login service, called TARA. tara-broker talks to it the same way a browser does.

```mermaid
sequenceDiagram
    actor You
    participant B as tara-broker
    participant T as State login (TARA)
    participant P as Portal
    You->>B: "Connect this portal"
    B->>T: start a login
    T-->>B: QR code
    B-->>You: shows the QR code
    You->>T: scan it with Smart-ID, enter PIN1 on the phone
    T-->>B: login confirmed
    B->>P: opens the session
    Note over B,P: tara-broker keeps this session alive from now on
```

## How an assistant reads something

```mermaid
sequenceDiagram
    participant A as AI assistant
    participant B as tara-broker
    participant P as Portal
    A->>B: a question, for example about your daughter
    B->>B: is this assistant allowed to read for her?
    B->>P: switch to her and check it worked
    B->>P: read what was asked
    P-->>B: data
    B-->>A: the answer, marked with whose data it is
    Note over B: writes down who asked for what — not the data itself
```

## Who decides what

You are the owner. Each assistant gets its own key, and you choose which people that key may read for. You can take a key back at any time, and a log shows every request an assistant made.

```mermaid
flowchart TB
    owner["You, the owner"]
    k1["Key for assistant A<br/>may read: you"]
    k2["Key for assistant B<br/>may read: one child"]
    log["Log: who asked for what, and when"]
    owner -- "creates, takes back" --> k1
    owner -- "creates, takes back" --> k2
    k1 --> log
    k2 --> log
    owner -- "reads" --> log
```
