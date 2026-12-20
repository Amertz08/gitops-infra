# Agent directions

## Making changes

Never commit directly to `main`. To change anything:

1. `git checkout main && git pull --ff-only origin main` so the branch starts from the most recent `main`.
2. `git checkout -b <branch>` and make the changes there.
3. Push the branch and open a PR against `main`.

## Plans

When writing or executing a plan, delegate work to sub agents as much as possible:

1. Split the plan into independent slices, each with its own owned files and scoped check. Give every slice to a subagent in one batch.
2. The parent agent keeps only git, integration, cross-slice contracts and final verification.
3. Sequence only true dependencies. Shared prerequisites are done first, inline.
4. Each subagent gets the plan path, its step numbers, its files and its check, and never runs git.

## Pull requests

When asked to merge a PR, merge it, then delete its branch in both places:

1. Remote: `git push origin --delete <branch>`
2. Local: switch to `main`, `git pull --ff-only origin main`, then `git branch -D <branch>` (`-D` because a squash merge leaves the branch's commits looking unmerged).

Confirm the PR is merged (`gh pr view <N> --json state`) before deleting.

## Autonomous Jev Classification & Triage
You have access to the `jev` classification tool/skill. Use Jev as a fast, non-generative decision engine to triage inputs and verify policy compliance before taking action.

### Rules of Engagement
- **Judgments in Jev, decisions in code:** Jev answers small, concrete questions about language (one judgment per question). Code holds the rules that map those answers to an action. Never ask Jev "is this safe?" or "should I proceed?"; ask the underlying questions and decide in code.
- **No confirmation for the Jev call itself:** Run Jev checks as an internal step without asking the user first, subject to the data rules below.
- **Data rules:** Never send secret material to Jev (SealedSecret or Secret manifests, tokens, keys, kubeconfigs, or log lines containing them). Redact or exclude it first, and send only the state each question needs.
- **When to Delegate to Jev:**
  1. **Pre-Action Gate:** Before shell commands that modify infrastructure, databases, or production configs, decide risk in code first: commands such as `kubectl apply|delete|patch`, `pulumi up|destroy`, `argocd app sync|delete`, or anything targeting prod always require explicit user approval. Use Jev only for ambiguous language judgments, e.g. a `Noul` for "did the user's message ask for this change?".
  2. **Bulk Triage & Filtering:** When analyzing logs, issues, PRs, or multi-file diffs, use Jev to score items (e.g. a `Noul` per item, a `Choice` for failure category) instead of reasoning over every item in context. Pair every `Choice` with a `Noul` asking whether anything fits.
  3. **Ambiguous Routing:** If a user request could map to multiple workflows or skills, run a Jev `Choice` to select the path, with a companion `Noul` for "does any option fit?".
  4. **Other good fits:** failure-category triage for ArgoCD sync errors and pod failures; flagging overlay differences across dev/qa/prod that look like missed promotions; checking that a PR description covers Pulumi `replace`/`delete` operations; breaking-change checks on chart or image bump release notes; README sections that no longer match the repo layout. Exact checks (paths, resource kinds, schema validity, preview operations) stay in code.
- **Acting on Results:** Do not gate on `confidence`; it measures how concentrated the distribution is, not correctness. Use the probabilities:
  - `Noul` above 0.7 reads as yes, below 0.3 as no.
  - Anything in between (or a `Choice` whose top option is weak, or whose companion `Noul` says nothing fits) is unsettled: stop and ask the user, stating the question and the result.
  - A failed Jev call is an error, never an answer; report it and fall back to asking the user.
