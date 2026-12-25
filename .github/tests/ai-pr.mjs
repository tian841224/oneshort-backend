import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { test } from 'node:test'

const repo = resolve(process.argv[2] || '../ai-pr-workflow')
const caller = readFileSync('.github/workflows/ai-pr.yml', 'utf8')
const sha = caller.match(/tian841224\/ai-pr-workflow\/\.github\/workflows\/pr\.yml@([a-f0-9]{40})\b/)?.[1]
assert.ok(sha, '呼叫端必須固定共用流程的提交')
const source = path => execFileSync('git', ['-C', repo, 'show', sha + ':' + path], { encoding: 'utf8' })

test('後端 AI PR 規則與固定版本相容', async t => {
  const root = mkdtempSync(join(tmpdir(), 'ai-pr-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const parser = join(root, 'parser')
  const save = (name, data) => writeFileSync(join(root, name), data)
  for (const dir of ['parser', 'tools/prompts', 'pr']) mkdirSync(join(root, dir), { recursive: true })

  // 與共用流程使用同一份解析器，僅在暫存目錄解開核對過的套件。
  const report = source('actions/report/action.yml')
  const url = report.match(/https:\/\/registry\.npmjs\.org\/yaml\/-\/yaml-[\d.]+\.tgz/)?.[0]
  assert.ok(url)
  const response = await fetch(url, { redirect: 'error', signal: AbortSignal.timeout(30000) })
  assert.ok(response.ok)
  const bytes = Buffer.from(await response.arrayBuffer())
  const hash = createHash('sha512').update(bytes).digest('base64')
  assert.ok(report.includes("'" + hash + "'"))
  save('yaml.tgz', bytes)
  execFileSync('tar', ['-xzf', join(root, 'yaml.tgz'), '-C', parser])
  const yaml = createRequire(import.meta.url)(join(parser, 'package'))
  const job = yaml.parse(caller).jobs.ai
  const inputs = job.with
  // 只解讀呼叫端使用的兩個變數，避免執行工作流程中的任意表達式。
  const gate = /^\$\{\{ vars\.(\w+) == 'true' && !vars\.(\w+) \}\}$/.exec(inputs.autofix)
  assert.ok(gate, '預期以功能開關和額外檔案清單共同限制自動修正')
  for (const [enabled, files, expected] of [
    ['true', undefined, true], ['true', '', true], ['true', 'scripts/a.go', false], ['false', '', false]
  ]) {
    const vars = { AUTOFIX_ENABLED: enabled, AI_PR_WRITE_FILES: files }
    assert.equal(vars[gate[1]] === 'true' && !vars[gate[2]], expected)
  }
  assert.doesNotMatch(job.if, /vars\./)
  assert.equal(inputs.track_issues, true)
  function script(action) {
    const step = yaml.parse(action).runs.steps.find(s => s.run.includes("<<'JS'"))
    return step.run.split("<<'JS'\n")[1].split('\nJS')[0]
  }

  const env = { HEAD_SHA: 'd'.repeat(40), GITHUB_OUTPUT: join(root, 'result'), SystemRoot: process.env.SystemRoot }
  function parse(purpose) {
    save('result', '')
    execFileSync(process.execPath, ['-'], {
      cwd: parser, input: script(report),
      env: { ...env, PURPOSE: purpose, PR_NUMBER: '7', REPORT: '83', GITHUB_REPOSITORY: 'local/server' }
    })
    return readFileSync(env.GITHUB_OUTPUT, 'utf8').trim()
  }
  const sample = (version, commit, details) => {
    const data = {
      reviewed_commit: commit.repeat(40), review_version: version, verdict: 'needs_changes',
      counts: { critical: 0, high: 0, medium: 1, low: 0, suggestion: 0 },
      findings: [{ id: 'F1', status: 'open', file: 'db/queries/a.sql', line: 1, severity: 'Medium' }]
    }
    if (details) {
      data.verdict = 'pass'
      data.counts.medium = 0
      data.counts.low = 1
      Object.assign(data.findings[0], { severity: 'Low' }, details)
    }
    return '<!-- claude-pr-review v=' + version + ' commit=' + data.reviewed_commit + ' -->\n---\n' +
      yaml.stringify(data) + '---\n審查結果\n'
  }
  save('history.json', '[]')
  const note = '需在本機確認'
  const privateFields = { summary: note, background: note, impact: note, recommendation: note, verification: note }
  save('report.md', sample(4, 'd', { ...privateFields, impact: '不可公開的測試內容' }))
  assert.match(parse('review'), /^verdict=unknown/)
  assert.ok(!readFileSync(join(root, 'report.md'), 'utf8').includes('不可公開的測試內容'))
  for (const details of [privateFields, {
    summary: '可讀性', background: '背景說明', impact: '影響說明', recommendation: '處理建議', verification: '驗證步驟'
  }]) {
    save('report.md', sample(4, 'd', details))
    assert.match(parse('review'), /^verdict=pass/)
    parse('issues')
    const issue = JSON.parse(readFileSync(join(root, 'requests.jsonl'), 'utf8'))
    assert.ok(issue.body.startsWith('<!-- review-issue pr=7 id=F1 -->'))
    assert.ok(issue.title.includes(details.summary))
    if (details.summary === note) {
      assert.match(issue.body, /請在本機核對/)
      assert.doesNotMatch(issue.body, /## 背景|## 問題與影響|## 建議作法|## 驗收條件/)
    } else {
      for (const value of Object.values(details)) assert.ok(issue.body.includes(value))
    }
  }

  save('report.md', sample(4, 'd'))
  for (const [commits, repeat] of [['abc', true], ['bbc', false]]) {
    save('history.json', JSON.stringify([...commits].map((c, i) => sample(i + 1, c))))
    assert.equal(parse('review'), 'verdict=needs_changes\nrepeat=' + repeat)
  }

  const paths = ['db/queries/q.sql', 'db/migrations/m.sql', 'internal/a/sqlcgen/out.go',
    'cmd/a.go', 'docs/a.md', 'internal/a.go', 'db/a.sql', 'cmd/b.go', 'docs/b.md']
  save('targets.json', JSON.stringify({
    required: [{ id: 'F1', file: 'db/queries/a.sql' }],
    optional: paths.map((file, i) => ({ file, id: 'F' + (i + 2) }))
  }))
  save('tools/prompts/fix.md', source('prompts/fix.md'))
  const mock = `
    import assert from 'node:assert/strict'
    let turn = 0
    globalThis.fetch = async (url, options) => {
      if (url.includes('/v1/models')) {
        return Response.json({ data: [{ id: 'claude-sonnet-newest', line: 'sonnet', lifecycle: 'active' }] })
      }
      const { model, messages } = JSON.parse(options.body)
      assert.equal(model, '${inputs.model || 'claude-sonnet-newest'}')
      if (!turn++) {
        assert.equal(messages[0].content.split('要修的編號：')[1].split('\\n')[0], 'F1、F5、F6、F7、F8、F9')
        const files = ['internal/a/sqlcgen/out.go', 'db/sqlcgen/out.go', 'scripts/a.go', 'db/queries/a.sql']
        const content = files.map((path, i) => ({
          type: 'tool_use', id: String(i), name: 'write_file', input: { path, content: 'example' }
        }))
        return Response.json({ stop_reason: 'tool_use', content })
      }
      assert.deepEqual(messages.at(-1).content.map(r => !!r.is_error), [true, true, true, false])
      return Response.json({ stop_reason: 'end_turn', content: [
        { type: 'text', text: 'fix(db): 修正查詢\\n\\n- 更新查詢' }
      ] })
    }
  `
  execFileSync(process.execPath, ['--input-type=module', '-'], {
    cwd: root, input: mock + script(source('actions/claude/action.yml')),
    env: { ...env, MODE: 'fix', RUNNER_TEMP: root, GITHUB_WORKSPACE: root, ANTHROPIC_API_KEY: 'fixture',
      AI_MODEL: inputs.model ?? '',
      WRITE_DIRS: inputs.write_dirs, PROTECTED_PATHS: inputs.protected_paths,
      OPTIONAL_FIX_EXCLUDE: inputs.optional_fix_exclude }
  })
  assert.equal(readFileSync(join(root, 'changed.txt'), 'utf8').trim(), 'db/queries/a.sql')
})
