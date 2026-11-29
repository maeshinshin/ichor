import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { checkDiscoveryCidr, MAX_DISCOVERY_CIDRS } from './discovery.ts'
import { isValidHostname } from './installDisk.ts'
import { diskRolesChoice, maxNetworkItems, networkChoice } from './machineSettings.ts'
import { autoPatchProblem } from './settings.ts'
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

const grab = (yaml: string, re: RegExp) => re.exec(yaml)!.slice(1)

const machineCrd = hostCrd
const macRe = new RegExp(grab(machineCrd, /mac is the link's permanent[^]*?pattern: (\S+)/)[0])
const [vlanMax, vlanMin] = grab(machineCrd, /vlanID puts[^]*?maximum: (\d+) minimum: (\d+)/).map(Number)
const volMax = Number(grab(machineCrd, /name is the user volume's name[^]*?maxLength: (\d+)/)[0])
const volRe = new RegExp(grab(machineCrd, /name is the user volume's name[^]*?pattern: (\S+)/)[0])
const sizeRe = new RegExp(grab(machineCrd, /maxSize caps a user volume[^]*?pattern: (\S+)/)[0])
const addrMax = Number(grab(machineCrd, /isCIDR\(self\) maxItems: (\d+)/)[0])

const mac = (m: string) => networkChoice({ mac: m, addressing: 'dhcp', addresses: '', gateway: '', dns: '', vlan: '' }).errors.mac === undefined
const vlan = (v: string) => networkChoice({ mac: 'aa:bb:cc:dd:ee:ff', addressing: 'dhcp', addresses: '', gateway: '', dns: '', vlan: v }).errors.vlan === undefined
const vol = (name: string, size: string) => diskRolesChoice({ ephemeral: '', volumes: [{ key: '{"wwid":"w"}', name, size }] }, '').ok

test('the machine network checks agree with the TalosMachine CRD', () => {
  for (const m of ['aa:bb:cc:dd:ee:ff', 'AA:BB:CC:DD:EE:FF', 'aa:bb:cc:dd:ee', 'aa-bb-cc-dd-ee-ff', 'aa:bb:cc:dd:ee:fg', 'aa:bb:cc:dd:ee:ff:00'])
    assert.equal(mac(m), macRe.test(m), m)
  assert.equal(mac('aa:bb:cc:dd:ee:ff'), true)
  assert.equal(mac('aa:bb:cc:dd:ee'), false)
  for (const v of ['1', '4094', '0', '4095', '-1', '1.5', 'x', '100'])
    assert.equal(vlan(v), Number.isInteger(Number(v)) && Number(v) >= vlanMin && Number(v) <= vlanMax, v)
  assert.equal(vlanMin, 1)
  assert.equal(vlanMax, 4094)
  assert.equal(maxNetworkItems, addrMax)
})

test('the disk volume checks agree with the TalosMachine CRD', () => {
  for (const n of ['data', 'a-1', 'A', 'a'.repeat(volMax), 'a'.repeat(volMax + 1), 'a_b', 'a b', 'a/b', ''])
    assert.equal(vol(n, ''), n.length > 0 && n.length <= volMax && volRe.test(n), n)
  for (const s of ['1GiB', '200GiB', '10MiB', '2TiB', '0GiB', '01GiB', '1GB', '1gib', '1', 'GiB'])
    assert.equal(vol('data', s), sizeRe.test(s), s)
  assert.equal(vol('data', '200GiB'), true)
  assert.equal(vol('data', '0GiB'), false)
})

test('the auto-patch window check agrees with the IchorInstallation CRD', () => {
  const winRe = new RegExp(grab(crd('ichor.maesh.dev_ichorinstallations.yaml'), /window is a daily[^]*?pattern: (\S+)/)[0])
  for (const w of ['22:00-02:00', '00:00-23:59', '24:00-02:00', '12:60-13:00', '9:00-10:00', '09:00-10:0', '09:00', '09:00-10:00x'])
    assert.equal(autoPatchProblem({ enabled: true, components: ['talos'], window: w }) === null, winRe.test(w), w)
  assert.equal(autoPatchProblem({ enabled: true, components: ['talos'], window: '22:00-02:00' }), null)
  assert.equal(autoPatchProblem({ enabled: true, components: ['talos'], window: '24:00-02:00' }), 'settings.badWindow')
})

test('the discovery range check agrees with the TalosCluster CRD', () => {
  const c = crd('ichor.maesh.dev_talosclusters.yaml')
  const max = Number(grab(c, /cidrs are IPv4 address ranges[^]*?maxItems: (\d+)/)[0])
  const minPrefix = Number(grab(c, /prefixLength\(\) >= (\d+)/)[0])
  assert.equal(MAX_DISCOVERY_CIDRS, max)
  for (const r of ['10.0.0.0/24', '10.0.0.0/25', '10.0.0.0/32', '10.0.0.0/23', '10.0.0.0/8', '10.0.0.0/0', '::1/128'])
    assert.equal(checkDiscoveryCidr(r, []) === 'ok', /^\d+\.\d+\.\d+\.\d+\/(\d+)$/.test(r) && Number(r.split('/')[1]) >= minPrefix, r)
  const full = ['10.0.1.0/24', '10.0.2.0/24', '10.0.3.0/24', '10.0.4.0/24']
  assert.equal(checkDiscoveryCidr('10.0.9.0/24', full.slice(0, max - 1)), 'ok')
  assert.equal(checkDiscoveryCidr('10.0.9.0/24', full.slice(0, max)), 'full')
})
