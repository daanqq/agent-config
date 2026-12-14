# FFF Search Rules

FFF is a fast file finder with frecency-ranked results (frequent/recent files first, git-dirty files boosted).

## Which Tool Should I Use?

- **`mcp_fff_grep`**: default tool. Searches file contents (definitions, usage, patterns). Use when you have a specific name or pattern.
- **`mcp_fff_find_files`**: explores which files/modules exist for a topic. Use when you do not have a specific identifier or are looking for a file.
- **`mcp_fff_multi_grep`**: OR logic across multiple patterns. Use for case variants (e.g. `['PrepareUpload', 'prepare_upload']`) or when you need to search 2+ different identifiers at once.

## Core Rules

### 1. Search BARE IDENTIFIERS only
Grep matches single lines. Search for ONE identifier per query:
- `+ 'InProgressQuote'` -> finds definition + all usages
- `+ 'ActorAuth'` -> finds enum, struct, all call sites
- `x 'load.*metadata.*InProgressQuote'` -> regex spanning multiple tokens, 0 results
- `x 'ctx.data::<ActorAuth>'` -> code syntax, too specific, 0 results
- `x 'struct ActorAuth'` -> adding keywords narrows results, misses enums/traits/type aliases
- `x 'TODO.*#\d+'` -> complex regex, use simple `'TODO'` then filter visually

### 2. NEVER use regex unless you truly need alternation
Plain text search is faster and more reliable. Regex patterns like `.*`, `\d+`, `\s+` almost always return 0 results because they try to match complex patterns within single lines.
If you need OR logic, use `mcp_fff_multi_grep` with literal patterns instead of regex alternation.

### 3. Stop searching after 2 greps, then READ the code
After 2 grep calls, you have enough file paths. Read the top result to understand the code.
Do NOT keep grepping with variations. More greps != better understanding.

### 4. Use `mcp_fff_multi_grep` for multiple identifiers
When you need to find different names (e.g. `snake_case` + `PascalCase`, or definition + usage patterns), use ONE `mcp_fff_multi_grep` call instead of sequential greps:
- `+ multi_grep(['ActorAuth', 'PopulatedActorAuth', 'actor_auth'])`
- `x grep 'ActorAuth' -> grep 'PopulatedActorAuth' -> grep 'actor_auth'` (3 calls wasted)

## Workflow

- **Have a specific name?** -> `mcp_fff_grep` the bare identifier.
- **Need multiple name variants?** -> `mcp_fff_multi_grep` with all variants in one call.
- **Exploring a topic / finding files?** -> `mcp_fff_find_files`.
- **Got results?** -> Read the top file. Do not grep again.

## Constraint Syntax

- For `mcp_fff_grep`: constraints go INLINE, prepended before the search text in `query`.
- For `mcp_fff_multi_grep`: constraints go in the separate `constraints` parameter.

Constraints MUST match one of these formats:
- Extension: `'*.rs'`, `'*.{ts,tsx}'`
- Directory: `'src/'`, `'quotes/'`
- Filename: `'schema.rs'`, `'src/main.rs'`
- Exclude: `'!test/'`, `'!*.spec.ts'`

Bare words without extensions are NOT constraints. `'quote TODO'` does NOT filter to quote files: it searches for `'quote TODO'` as text.
- `+ 'schema.rs TODO'` -> searches for `'TODO'` in `schema.rs`
- `+ 'quotes/ TODO'` -> searches for `'TODO'` in the `quotes/` directory
- `x 'quote TODO'` -> searches for literal text `'quote TODO'`, finds nothing

Prefer broad constraints:
- `+ '*.rs query'` -> file type
- `+ 'quotes/ query'` -> top-level dir
- `x 'quotes/storage/db/ query'` -> too specific, misses results

## Output Format

Grep results auto-expand definitions with body context (struct fields, function signatures).
This often provides enough information without a follow-up `read_file` call.
Lines marked with `|` are definition body context. `[def]` marks definition files.
`-> Read` suggestions point to the most relevant file; follow them when you need more context.

## Default Exclusions

If results are cluttered with irrelevant files, exclude them:
- `!tests/` - exclude tests directory
- `!*.spec.ts` - exclude test files
- `!generated/` - exclude generated code
