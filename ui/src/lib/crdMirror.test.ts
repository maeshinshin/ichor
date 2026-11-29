import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { isValidHostname } from './installDisk.ts'
import { userNameOk } from './users.ts'

// The UI checks mirror CRD rules; read the rules from the generated CRDs so they cannot drift.
const crd = (f: string) => readFileSync(new URL(`../../../config/crd/bases/${f}`, import.meta.url), 'utf8').replace(/\s+/g, ' ')

const userCrd = crd('ichor.maesh.dev_ichorusers.yaml')
const userRe = new RegExp(/self\.metadata\.name\.matches\('([^']+)'\)/.exec(userCrd)![1])
const userMax = Number(/size\(self\.metadata\.name\) <= (\d+)/.exec(userCrd)![1])

const hostCrd = crd('ichor.maesh.dev_talosmachines.yaml')
const hostRe = new RegExp(/hostname: [^]*? pattern: (\S+) type: string/.exec(hostCrd)![1])
const hostMax = Number(/hostname: [^]*? maxLength: (\d+)/.exec(hostCrd)![1])
const labelMax = Number(/size\(l\) <= (\d+)/.exec(hostCrd)![1])

const userOk = (n: string) => userRe.test(n) && n.length <= userMax
const hostOk = (h: string) => h.length <= hostMax && hostRe.test(h) && h.split('.').every((l) => l.length <= labelMax)

test('userNameOk agrees with the IchorUser CRD name rule', () => {
  const cases = ['alice', 'a-1', 'a'.repeat(63), 'a'.repeat(64), '1alice', '9', '0-a', 'a-', '-a', 'A', 'a_b', '']
  for (const n of cases) assert.equal(userNameOk(n), userOk(n), JSON.stringify(n))
  assert.equal(userNameOk('1alice'), false)
  assert.equal(userNameOk('alice'), true)
})

test('isValidHostname agrees with the TalosMachine CRD hostname rule', () => {
  const l63 = 'a'.repeat(63)
  const cases = ['node-1.example.com', 'node-1', l63, l63 + '.example.com', 'a'.repeat(64), 'a'.repeat(64) + '.example.com', 'a..b', '-a', 'A', 'a.b-']
  for (const h of cases) assert.equal(isValidHostname(h), hostOk(h), JSON.stringify(h))
  assert.equal(isValidHostname('a'.repeat(64)), false)
  assert.equal(isValidHostname(l63 + '.example.com'), true)
})
