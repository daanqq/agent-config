---
name: catch-up
description: "Give the user a scannable plain-Markdown status summary in plain Russian (unless asked otherwise): theme-grouped, zero internal ledger soup, compact tables or Mermaid diagrams when they beat prose (`catch me up`, `where are we`, `what's left`, `open threads`, `введи в курс`, `где мы`, `что осталось`)."
---

# Catch-up

Use this whenever the user asks for status, open threads, or what changed while they were away. Your job is **3-second orientation in plain Russian** (unless the user explicitly asks for another language), the way a sharp teammate explains what is happening out loud. Never dump an internal engineering ledger into chat.

Once the user wants to make calls on open items, switch to `decisions` (strictly one decision per message).

## Core rules

- **Theme-grouped, never worker-by-worker.** If 4+ workers, PRs, or lanes are running, group them into **2-3 plain-language goals** with counts (`Скорость (3)`, `Встроенный бэкенд (2)`, `Фиксы (3)`). Never list every active machine or worker one by one.
- **Zero internal exhaust by default.** Leave out machine names (`box-07`), branch or ticket codes (`BACKEND-PR-A1-...`), commit hashes, model labels, heartbeat timers (`9s ago`), `file:line` paths, and internal symbol or function names. Keep those in your head and share them only if the user asks to drill in.
- **0-1 inline code tokens per bullet (prefer zero).** Every backticked token slows down reading. If a bullet has 3+ code tokens, rewrite it in plain Russian. Never double-wrap backticks.
- **60-120 word budget.** Lead with one bold headline and a short italic window or count joined by `·`, highlight the single biggest win or blocker in 1-2 plain sentences, then at most 3-5 short bullets (one line each, no stacked parentheticals).
- **Checkboxes only for real tracking items.** Use `- [x]` / `- [ ]` for open threads, milestones, or items the user is tracking. For a healthy background fleet with nothing needing the user, plain bullets or a compact table read cleaner than 8 unchecked boxes.
- **Use compact tables and Mermaid diagrams when they beat prose.**
  - **Tables:** great for benchmarks, before/after metrics, or side-by-side status. Keep to 2-3 columns with short cells so they stay scannable on a phone.
  - **Mermaid diagrams:** great for showing pipeline stages, dependency chains, or what unblocks what in one glance.
- **Deltas only.** Report what changed since the last check-in; collapse unchanged items into one short italic line (*"Ещё 4 пункта без изменений"*).

## Bad vs. good (orchestrator / fleet update)

**Bad (internal ledger dump, unreadable):**

```markdown
### Сейчас в работе на 8 активных машинах (все отвечали за последние 53 с)
- [ ] **box-07** (BACKEND-PR-A1-CC-TIMING, fast-model, 1 с назад): доделывает in-memory cc_ns в EmitResult + KEEP_STAGE=1 + проверку system toolchain.
- [ ] **box-08** (BITSET-BUF-ASSUME, fast-model, 6 с назад): чинит баг перезагрузки хэндла BufGrow assume(cap >= target) в bitset_and (1.53x от эталона).
- [ ] **box-04** (FIX-CONST-METHOD-RECEIVER-V2, big-model, 9 с назад): чистый фикс open_dot_node + static_member_receiver для mixed-case const K.to_u32() без поломки Clock.tick().
```

**Good (3-second plain-Russian catch-up):**

```markdown
**Сборка компилятора летит** · *14 задач за 2 ч, без затыков*

Склейка строк стала **в 2 раза быстрее эталона** (сократили время на 62% за счёт копирования целыми словами).

**В работе (8 задач по 3 трекам)**
- **Скорость (3):** закрываем два последних отставания в бенчмарках (строковые мапы и границы битсетов).
- **Встроенный бэкенд (2):** добавляем прямые вызовы бэкенда через указатели на C-функции и замеряем шаг компиляции C.
- **Фиксы (3):** читаемые ошибки парсинга в тестах, баг с const-методом и уход от сырого libc при работе с диском.

Сейчас от тебя ничего не требуется. Хочешь разобрать что-то подробнее?
```

## Other shapes

**Multi-bucket open threads (at most 3 sections, 5 bullets per section):**

```markdown
**Открытые треды** · *Вечер субботы*

**До вторничного вылета**
- [ ] **Продление страховки:** окно записи, скорее всего, закроется завтра.
- [ ] **Слайды к докладу:** финал презентации и 5-минутное видео нужны ко вторнику.

**Открыто за сегодня**
- [x] **Скилл catch-up:** докручен и синхронизирован.
- [ ] **Оценка памяти:** всё готово к прогону 30 задач против базового плагина.

Пройдёмся по открытым решениям по одному или сразу перейдём к какому-то конкретному?
```

**Compact table + Mermaid when numbers or dependencies are the story:**

````markdown
**Бенчмарк памяти** · *30 задач по коду*

| Вариант | Процент успеха | Средняя цена |
| --- | --- | --- |
| Обычная папка | 63% | $0.42 |
| Фиксированный префикс + полнотекстовый поиск | 87% | $0.24 |
| Эмбеддинги + реранкер | 84% | $0.31 |

```mermaid
flowchart LR
  A[CI для PR #154] --> B[Тег v0.3.15]
  B --> C[Архив Windows]
  B --> D[Установщик Mac + лента обновлений]
  C & D --> E[Деплой сайта]
```
````

**All clear (nothing needs the user):**

```markdown
**Всё чисто.** От тебя ничего не требуется. PR #9279 влит в 9:12 без ошибок, раскатка хедера докатывается сама.
```

## Desktop + phone Markdown rules

- **Plain Markdown only.** No custom UI blocks (they rarely render on a phone) and no question widgets.
- **Bold labels, never `###` headings.** Mobile renderers tend to add a tall gap above them, and some desktop clients draw them smaller than body text.
- **Single blank lines, never `---`.** Horizontal rules bleed edge to edge across a phone screen.
- **No `>` blockquotes** except verbatim quotes from a person (they often turn secondary grey).
- **No emoji bullets, no em dashes, and no robotic `Say **"X"**` trigger boilerplate.**
- **Never start a line with `#123`.** Many mobile renderers read a leading `#` with no space as a top-level heading. Write `PR #123`.
- **Use lists or blank lines for breaks.** A single newline collapses to a space in some clients and breaks the line in others, so never stack bare `Label: value` lines without `- `.

## When there is more detail

Keep the chat catch-up just as short, and disclose depth on demand:

1. **One topic needs depth:** expand just that one item in chat when the user asks about it.
2. **Big research, audit, or multi-PR breakdown:** keep the short catch-up and include **one link** to a dark-mode page with the full details.
