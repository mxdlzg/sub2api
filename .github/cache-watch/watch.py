"""Read upstream metadata only. All writes are confined to our fork."""
import hashlib
import json
import os
import re
import subprocess
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

FORK = "mxdlzg/sub2api"
UPSTREAM = "Wei-Shaw/sub2api"
BRANCH = "fix/codex-cache-v2"
BASE = "v0.2.28"
CODEX = "rust-v0.177.3"
TITLE = "[Cachefix] Sub2API、Codex 与 OpenAI API 变更追踪"
MARKER = "<!-- cache-watch-v1 -->"
PULLS = {
    8985: "默认提示词进入缓存前缀",
    9014: "保留 Codex developer 前缀",
    9375: "GPT-6.3 Astra",
    9376: "GPT-6.3 Astra 协议及计费",
}
DOCS = {
    "缓存规则": "docs/guides/prompt-caching",
    "缓存诊断": "docs/guides/prompt-caching/diagnostics",
    "前缀保持": "docs/guides/keep-prefix-unchanged",
    "Responses 请求参数": "reference/resources/responses/methods/create",
    "模型迁移": "docs/guides/latest-model",
    "Astra 计费": "docs/models/gpt-6.3-astra",
    "API 更新日志": "docs/changelog",
}


def api(repo, path, method="GET", **fields):
    if method != "GET" and repo != FORK:
        raise ValueError("upstream is read-only")
    command = ["gh", "api", "--method", method, f"repos/{repo}/{path}".rstrip("/")]
    if fields:
        command += ["--input", "-"]
    return json.loads(subprocess.check_output(command, input=json.dumps(fields) if fields else None,
                                              text=True, timeout=45))


def git(*args, check=True):
    # The comparison must never check out, build or run upstream content.
    return subprocess.run(["git", *args], capture_output=True, text=True, check=check,
                          timeout=90, env={k: v for k, v in os.environ.items() if k != "GH_TOKEN"})


def release(repo, prefix):
    data = api(repo, "releases/latest")
    tag = data["tag_name"]
    if data["prerelease"] or data["draft"] or not re.fullmatch(prefix + r"v\d+\.\d+\.\d+", tag):
        raise ValueError(f"Unexpected stable tag in {repo}")
    return tag


def upgrade(tag):
    def version(value):
        return tuple(map(int, value[1:].split(".")))

    if version(tag) <= version(BASE):
        return "当前基线已覆盖该稳定版本。"

    git("fetch", "--no-tags", f"https://github.com/{UPSTREAM}.git", f"refs/tags/{tag}")
    sha = git("rev-parse", "FETCH_HEAD^{commit}").stdout.strip()
    target = f"refs/remotes/origin/{BRANCH}"
    ancestor = git("merge-base", "--is-ancestor", sha, target, check=False)
    if ancestor.returncode == 0:
        return "维护分支已合入这个版本。"
    if ancestor.returncode != 1:
        ancestor.check_returncode()
    candidate = git("merge-tree", "--write-tree", "--name-only", "--no-messages", "-z",
                    target, sha, check=False)
    details = "Git 未发现文本冲突，仍需在 Actions 中回归测试。"
    if candidate.returncode == 1:
        names = candidate.stdout.split("\0")[1:]
        paths = [name for name in names if re.fullmatch(r"[\w./-]+", name)]
        details = "存在合并冲突，请人工处理。" + " ".join(f"`{name}`" for name in paths[:15])
    else:
        candidate.check_returncode()

    # A release branch always points at the original tag's peeled commit.
    # Never move an existing ref or reopen a rejected upgrade.
    head = f"cache-watch/{tag}"
    history = api(FORK, f"pulls?state=all&base={BRANCH}&head=mxdlzg:{head}")
    if history:
        pr = history[0]
        return f"[升级 PR {pr['number']}](https://github.com/{FORK}/pull/{pr['number']}) ({pr['state']})。{details}"
    refs = api(FORK, f"git/matching-refs/heads/{head}")
    existing = next((r for r in refs if r["ref"] == f"refs/heads/{head}"), None)
    if existing and existing["object"]["sha"] != sha:
        return f"`{head}` 与上游标签指向不同提交，已停止自动升级。{details}"
    try:
        if not existing:
            api(FORK, "git/refs", "POST", ref=f"refs/heads/{head}", sha=sha)
        pr = api(FORK, "pulls", "POST", title=f"chore(cachefix): 同步 {tag}", base=BRANCH,
                 head=head, draft=True, body=f"核对上游稳定版 `{tag}`（`{sha}`）。{details}\n\n"
                 "请检查缓存补丁、上游工作流和权限变更，并在 GitHub Actions 验证后再发布。")
        return f"[升级 PR {pr['number']}](https://github.com/{FORK}/pull/{pr['number']}) (open)。{details}"
    except subprocess.CalledProcessError:
        print("::warning::Cannot create a draft upgrade PR. Review the comparison and repository permissions.")
        return f"自动创建草稿 PR 受限，[查看差异](https://github.com/{FORK}/compare/{BRANCH}...{sha})。{details}"


def fingerprint(url):
    request = urllib.request.Request(url, headers={"User-Agent": "sub2api-cache-watch/1.0"})
    try:
        with urllib.request.urlopen(request, timeout=20) as response:
            data = response.read(16 * 1024 * 1024)
        if not data.strip() or data.lstrip().startswith(b"<") or len(data) >= 16 * 1024 * 1024:
            return None
        return hashlib.sha256(data.replace(b"\r\n", b"\n").strip()).hexdigest()[:16]
    except (OSError, ValueError):
        return None


def issue():
    # Match only our own automation. User-provided issue text is never executed.
    for page in range(1, 11):
        rows = api(FORK, f"issues?state=all&per_page=100&page={page}")
        for row in rows:
            if ("pull_request" not in row and row["user"]["login"] == "github-actions[bot]"
                    and (row["body"] or "").startswith(MARKER)):
                return row
        if len(rows) < 100:
            return None
    raise RuntimeError("Too many issues to safely identify the tracking report")


def main():
    if os.environ["GITHUB_REPOSITORY"] != FORK:
        raise RuntimeError("Only the managed fork can run this workflow")
    repo = api(FORK, "")
    current = issue() if repo["has_issues"] else None
    previous = current["body"].replace("\r\n", "\n") if current else ""
    sub = release(UPSTREAM, "")
    codex = release("openai/codex", "rust-")
    lines = [MARKER, "## 稳定版本", "",
             f"- [Sub2API {sub}](https://github.com/{UPSTREAM}/releases/tag/{sub}) · 起始基线 `{BASE}`",
             f"- [Codex {codex}](https://github.com/openai/codex/releases/tag/{codex}) · 对照版本 `{CODEX}`",
             f"- [维护分支](https://github.com/{FORK}/tree/{BRANCH}) · {upgrade(sub)}",
             "", "## 上游补丁", ""]
    for number, description in PULLS.items():
        pr = api(UPSTREAM, f"pulls/{number}")
        state = "已合并，检查是否移除重复补丁" if pr["merged"] else ("已关闭" if pr["state"] == "closed" else "待合并")
        lines.append(f"- [PR {number}](https://github.com/{UPSTREAM}/pull/{number}) {description} · {state} · `{pr['head']['sha'][:12]}`")

    sources = {name: f"https://developers.openai.com/api/{path}.md" for name, path in DOCS.items()}
    for path in ["models-manager/models.json", "core/src/client.rs", "codex-api/src/common.rs",
                 "app-server/src/request_processors/turn_processor.rs"]:
        sources[path] = f"https://raw.githubusercontent.com/openai/codex/{codex}/codex-rs/{path}"
    lines += ["", "## 接口文档与 Codex 源码", "", "指纹变动时，检查模型、提示词顺序、缓存时长和计费字段。", ""]
    warnings = []
    with ThreadPoolExecutor(max_workers=4) as pool:
        for (name, url), digest in zip(sources.items(), pool.map(fingerprint, sources.values())):
            prefix = f"- [{name}]({url}) · "
            if not digest:
                warnings.append(name)
                old = re.search(re.escape(prefix) + r"`([0-9a-f]{16})`", previous)
                digest = old[1] if old else "暂无数据"
            lines.append(f"{prefix}`{digest}`")

    lines += ["", f"[历次检查及读取失败详情](https://github.com/{FORK}/actions/workflows/cache-watch.yml)"]
    body = "\n".join(lines)
    changes = [line for line in lines if line.startswith("- ") and line not in previous.splitlines()]
    with Path(os.environ["GITHUB_STEP_SUMMARY"]).open("a") as summary:
        if previous:
            summary.write("## 本次变化\n\n" + ("\n".join(changes) or "没有变化。") + "\n\n")
        if warnings:
            summary.write("本次读取失败，暂用上次指纹或标记为暂无数据：" + "、".join(warnings) + "\n\n")
            print("::warning::Some upstream sources were unavailable. Check the step summary.")
        summary.write(body + "\n")
    if not repo["has_issues"]:
        print("::warning::Issues disabled. The report is available in the Actions summary.")
    elif not current:
        api(FORK, "issues", "POST", title=TITLE, body=body)
    elif body != previous:
        api(FORK, f"issues/{current['number']}", "PATCH", body=body)


if __name__ == "__main__":
    main()
