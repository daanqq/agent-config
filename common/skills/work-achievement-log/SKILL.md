---
name: work-achievement-log
description: Collect annual or period work achievements and SpaceHub/GitLab evidence into Russian achievements.md and tickets.md, or draft a self-assessment from them. Use when asked to compile yearly achievements, backfill completed tasks/MRs, or prepare a performance review.
---

# Work achievement log (one-shot collection and self-assessment)

Compile a developer's impact for a year or review period from primary evidence into two plain-Markdown files written in **Russian**: `achievements.md` (outcomes, scoreboard, theme rollups) and `tickets.md` (SpaceHub tasks, GitLab MRs, incidents, reviews, and reusable outputs).

This skill runs on demand (typically once per year or review cycle). Do not add global `AGENTS.md` / `GEMINI.md` standing rules or automatic per-session logging.

## Steps

1. **Fix scope.** Confirm the review period (default: current calendar year `YYYY-01-01..YYYY-12-31`), output directory outside working repositories (default: `~/notes/achievements/<period>/`), author identity (SpaceHub user, GitLab username, git author name/email), target repositories (for example `~/echat`, `~/deploy/env/development/services/*`, `~/agent-config`), and an optional prior self-assessment or employer grading rubric for headings. Done when period, output directory, author identity, and source list are explicit.
2. **Collect evidence (read-only).** Reconstruct strictly from primary sources, in order of signal:
   - **SpaceHub** via read-only MCP `sph-issues` (`find_issues`, `get_issue`, `get_merge_requests`): tasks (`T-<id>`), programming works (`J-<id>`), scope, outcomes, and linked MRs.
   - **GitLab MRs and git history**: authored and reviewed MRs (`glab mr list` / `glab api` when authenticated) and `git log --author=<author> --since=<start> --until=<end> --no-merges --oneline` across target repositories.
   - **Session history** via MCP `session-log` (`sessions_list`, `sessions_search`, `sessions_read`): investigations, production defects caught without a ticket, architectural decisions, unblocking, and tooling improvements that never had a standalone task.
   - **Local docs and prior review**: design docs, incident write-ups, or last period's self-assessment (for objective structure and rubric headings).
   - **Mars / incident logs**: cite confirmed incidents surfaced by tasks or sessions; do not scrape unrelated systems.
   Done when every accessible source in scope has been queried for the full period and unavailable sources are reported explicitly.
3. **Write or update `tickets.md` and `achievements.md`.** Write all entries, tables, and rollups in **Russian** (keep technical terms, service names, `T-ID`s, MR links, and metrics as-is). If the files already exist, read both first: update task/MR rows in place, append new outcomes, and never silently rewrite prior dated entries (append corrections as dated notes). Done when every claim in `achievements.md` links to a concrete evidence item (`T-ID`, MR, commit, doc, or session) in `tickets.md` and scoreboard totals match the ledger.
4. **Draft self-assessment (when requested).** Turn the theme rollups and scoreboard into review-ready Russian paragraphs mapped to the user's objective headings or grading rubric. Done when every metric and claim traces back to an evidence reference.

## File skeletons

Store both files outside team repositories:

```text
~/notes/achievements/<period>/achievements.md
~/notes/achievements/<period>/tickets.md
```

### `achievements.md`

```markdown
# Достижения за <период> - <имя> (<команда>)

**Период: YYYY-MM-DD .. YYYY-MM-DD.** Сводка результатов с метриками и ссылками на доказательства для self-assessment и грейдинга.

## Сводные метрики (<дата>)
| Метрика | Итог за период |
|---|---|
| <6-12 ключевых показателей: фичи, MR, инциденты, производительность, ревью, инструменты> | |

## Итоги по направлениям (черновик self-assessment)
### T1 - <направление через продуктовый или инженерный эффект>
<3-6 предложений: главный результат и эффект первыми, затем цифры, затем честная атрибуция>

## Хронология
### <Месяц ГГГГ>
**YYYY-MM-DD - <короткий заголовок>.** <результат с цифрами и атрибуцией>. *Доказательства:* <T-ID / MR / путь>.

## Переходящие пункты (в работе)
| Пункт | Следующий шаг | Статус |
|---|---|---|
```

Theme rollups (4-6 paragraphs) are what actually gets submitted in a review; the scoreboard backs them with numbers; the chronological log feeds both.

### `tickets.md`

```markdown
# Реестр задач и MR за <период> - <имя>

Сводка задач, MR, инцидентов и инженерных артефактов, которые я реализовал, драйвил или на которые повлиял, с фиксацией **почему это было важно** и **что получилось на выходе**.

## Сводка по количеству
| Категория | Сделано мной | Драйвил / ревьюил / влиял | Закрыто с результатом |
|---|---|---|---|

## 1. Продуктовые и фичевые задачи (SpaceHub / MR)
| Дата | Задача / MR | Суть | Почему это было важно | Роль и итог |
|---|---|---|---|---|

## 2. Баги и продакшен-инциденты
## 3. Архитектура, техдолг, производительность и инфраструктура
## 4. Ревью, разблокировка и влияние на решения
## 5. Переиспользуемые артефакты (инструменты, скиллы, документация, автоматизация)
```

## Entry quality rubric

Weak (activity only):

> Работал над рефакторингом чата. Сделал несколько MR, починил баг с уведомлениями и поучаствовал в ревью.

Strong (outcome, metrics, attribution, evidence):

> **2026-09-14 - Снижение p95 рендера списка диалогов и фикс утечки подписок.** Спроектировал и внедрил виртуализацию списка и отмену устаревших запросов в `tidy-client`: p95 переключения чата снизился с 420 мс до 95 мс, устранён рост памяти при длинной сессии (проверено профилем Chrome DevTools). Параллельно выявил гонку в бэкенд-эндпоинте и подготовил воспроизведение для бэкенд-разработчика, который внёс фикс. *Доказательства:* `T-123456`, MR `!412`, `!418`.

Apply four habits to every entry:

- **Lead with the outcome, not the task.** State measurable impact ("снизил p95 на 77%", "закрыл класс регрессий") before listing tickets or MRs.
- **Log negative findings and catches.** Bugs caught before release, broken migrations verified on staging, or false assumptions disproved with data are high-signal evidence of rigour.
- **Log influence and unblocking.** Design/MR pushback resolved with evidence, unblocked colleagues, or cross-team issues driven to closure often carry more weight than routine coding.
- **Log reusable methods and tooling.** Scripts, checks, skills, templates, stand improvements, or guidelines adopted by others count both as delivery and as force multiplication.

## Boundaries and attribution

- **Personal record, own work only.** Keep files in a personal directory outside team/shared repos; do not evaluate or log other people's performance.
- **Honest attribution, zero fabrication.** Never invent metrics or impact. Explicitly separate "спроектировал, исследовал, драйвил, провёл ревью" from "реализовал в коде" when work was shared.
- **No secrets or confidential payloads.** Never paste tokens, passwords, cookies, session dumps, PII, full production configs, or sensitive business payloads. Record shape and magnitude ("15 из 17 сервисов", "убрал 3 дублирующих запроса"), and reference `T-ID`, MR URL, or local path instead.
- **Human review before submission.** Remind the user to verify every number, attribution, and evidence link before pasting text into a formal HR or grading review.
