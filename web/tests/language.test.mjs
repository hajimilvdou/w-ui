import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import ts from 'typescript'
import { tr } from '../src/shared/language.ts'
import { errorMessage } from '../src/shared/apiErrors.ts'

test('语言选择限管理端和用户中心，用户输入中的占位符不会二次替换', async t => {
  const key = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  t.after(() => {
    delete globalThis.document
    if (key) Object.defineProperty(globalThis, 'localStorage', key)
    else delete globalThis.localStorage
  })
  const label = fn => fn('用户 {0} 使用 {1}', '{1} for {0}', '{1}', 'A')
  assert.equal(label(tr), '用户 {1} 使用 A')
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: { getItem: () => 'en' } })
  for (const panel of ['admin', 'user', undefined]) {
    const documentElement = { dataset: { panel } }
    globalThis.document = { documentElement }
    const lang = await import('../src/shared/language.ts?panel=' + panel)
    assert.equal(label(lang.tr), panel ? 'A for {1}' : '用户 {1} 使用 A')
    assert.equal(documentElement.lang, panel ? 'en' : undefined)
  }
  assert.equal(errorMessage('当前账号没有此操作权限').includes('permission'), true)
  assert.equal(errorMessage('自定义诊断'), '自定义诊断')
})

test('逐页核对双语文案，参数和占位符数值一致', () => {
  const slots = s => [...s.matchAll(/\{(\d+)\}/g)].map(m => Number(m[1])).sort()
  for (const group of ['admin', 'user', 'shared']) {
    const dir = new URL('../src/' + group + '/', import.meta.url)
    for (const file of fs.readdirSync(dir, { recursive: true }).filter(name => /\.tsx?$/.test(name))) {
      const source = ts.createSourceFile(file, fs.readFileSync(new URL(file, dir), 'utf8'), ts.ScriptTarget.Latest)
      function visit(node) {
        if (ts.isJsxText(node) || (ts.isJsxAttribute(node) && node.initializer && ts.isStringLiteral(node.initializer))) {
          assert.doesNotMatch(node.getText(source), /\p{Script=Han}/u, file + ' ' + node.getText(source))
        }
        if (ts.isCallExpression(node) && ts.isIdentifier(node.expression) && node.expression.text === 'tr') {
          const [zh, en, ...values] = node.arguments
          const at = file + ' ' + zh.text
          assert.ok(ts.isStringLiteral(zh) && ts.isStringLiteral(en) && en.text.trim(), at)
          assert.doesNotMatch(zh.text + en.text, /&(?:apos|nbsp|amp|gt|lt|quot|#\d+);/, at)
          assert.doesNotMatch(en.text, /\p{Script=Han}/u, at)
          assert.deepEqual(slots(zh.text), slots(en.text), at)
          assert.deepEqual([...new Set(slots(zh.text))], values.map((_, i) => i).sort(), at)
        }
        ts.forEachChild(node, visit)
      }
      visit(source)
    }
  }
})
