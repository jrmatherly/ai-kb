import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import { runInNewContext } from 'node:vm'
import test from 'node:test'
import { compileScript, compileTemplate, parse } from '@vue/compiler-sfc'
import ts from 'typescript'
import { createRenderer, h, nextTick, reactive, ref } from 'vue'
import { renderToString } from 'vue/server-renderer'

const require = createRequire(import.meta.url)
const filename = fileURLToPath(new URL('./DataSourceEditorDialog.vue', import.meta.url))
const { descriptor } = parse(readFileSync(filename, 'utf8'), { filename })
const script = compileScript(descriptor, { id: 'datasource-editor-test' }).content
  .replace('__expose();', '')
  .replace('return __returned__', '__expose(__returned__); return __returned__')
const compiled = ts.transpileModule(script, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
}).outputText
const gitConnectorKeysModule = ts.transpileModule(
  readFileSync(fileURLToPath(new URL('./gitConnectorKeys.ts', import.meta.url)), 'utf8'),
  { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 } },
).outputText
const connectorTypesModule = ts.transpileModule(
  readFileSync(fileURLToPath(new URL('./connectorTypes.ts', import.meta.url)), 'utf8'),
  { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 } },
).outputText

// Copies a value out of the component's vm realm so deepEqual compares structure only.
const plain = (value: unknown) => JSON.parse(JSON.stringify(value))

// Lets un-awaited API calls (e.g. loadResources fired by nextStep) settle.
const flush = async () => {
  await new Promise(resolve => setImmediate(resolve))
  await nextTick()
}

async function fixture({
  configured = true,
  create = false,
  type = 'gitlab',
  settings = { projects: [{ project_id: '123', paths: [] }] },
  resources = [],
  dataSource = null,
  typesReply = Promise.resolve(),
  typesFail = false,
  types = undefined as any[] | undefined,
}: {
  configured?: boolean
  create?: boolean
  type?: string
  settings?: Record<string, unknown>
  resources?: any[]
  dataSource?: any
  typesReply?: Promise<void>
  typesFail?: boolean
  types?: any[]
} = {}) {
  const calls: Array<{ method: string; args: any[] }> = []
  let typesCalls = 0
  const warnings: string[] = []
  let storedToken = configured ? 'expired-token' : ''
  const api = {
    async validateCredentials(type: string, credentials: Record<string, string>) {
      calls.push({ method: 'validateCredentials', args: [type, { ...credentials }] })
      if (credentials.access_token !== 'rotated-token') throw new Error('gitlab API /user: status 401')
    },
    async validateConnection(id: string) {
      calls.push({ method: 'validateConnection', args: [id] })
      if (storedToken !== 'rotated-token') throw new Error('gitlab API /user: status 401')
    },
    async updateDataSource(id: string, data: any) {
      calls.push({ method: 'updateDataSource', args: [id, JSON.parse(JSON.stringify(data))] })
      // The main update endpoint deliberately preserves stored credentials.
    },
    async putDataSourceCredentials(id: string, credentials: Record<string, string>) {
      calls.push({ method: 'putDataSourceCredentials', args: [id, { ...credentials }] })
      storedToken = credentials.access_token
    },
    async createDataSource(data: any) {
      calls.push({ method: 'createDataSource', args: [JSON.parse(JSON.stringify(data))] })
      return { data: { id: 'source-temp' } }
    },
    // Lazy picker: the first call lists roots, later calls list one level.
    async listResources(id: string, parentId?: string) {
      calls.push({ method: 'listResources', args: [id, parentId] })
      return { data: resources.filter(r => (parentId ? r.parent_id === parentId : !r.parent_id)) }
    },
    async listResourcesForConfig(config: any, parentId?: string) {
      calls.push({ method: 'listResourcesForConfig', args: [JSON.parse(JSON.stringify(config)), parentId] })
      return { data: resources.filter(r => (parentId ? r.parent_id === parentId : !r.parent_id)) }
    },
    async deleteDataSource(id: string) {
      calls.push({ method: 'deleteDataSource', args: [id] })
    },
    async triggerSync(id: string) {
      calls.push({ method: 'triggerSync', args: [id] })
    },
    async resolveResourceAncestors(id: string, ids: string[]) {
      calls.push({ method: 'resolveResourceAncestors', args: [id, ids] })
      return { data: { ancestors: [] } }
    },
    // GET /datasource/types answers with a bare array: the whole catalog, an excluded
    // type marked enabled: false. The others omit the field, as an older backend does.
    async getConnectorTypes() {
      typesCalls++
      await typesReply
      if (typesFail) throw new Error('network')
      return types ?? [
        { type: 'feishu', capabilities: ['incremental', 'deletion_sync', 'full_sync_reconcile'] },
        { type: 'confluence', capabilities: ['incremental', 'deletion_sync', 'full_sync_reconcile'] },
        { type: 'dingtalk', capabilities: ['incremental', 'deletion_sync', 'full_sync_reconcile'] },
        { type: 'notion', capabilities: ['incremental'] },
        { type: 'lark', capabilities: ['incremental', 'deletion_sync', 'full_sync_reconcile'], enabled: false },
      ]
    },
  }
  const props = reactive({
    visible: false, kbId: 'kb-one',
    dataSource: create ? null : dataSource || {
      id: 'source-one', name: 'GitLab', type,
      credentials: { credentials: { configured } },
      config: { resource_ids: [], settings },
      sync_schedule: '0 0 */6 * * *', sync_mode: 'incremental',
      conflict_strategy: 'overwrite', sync_deletions: true,
    },
  })
  const exports: any = {}
  runInNewContext(compiled, {
    exports,
    require(name: string) {
      if (name === 'vue') return require('vue')
      if (name === 'vue-i18n') return { useI18n: () => ({ t: (key: string) => key }) }
      if (name === 'tdesign-vue-next') return { MessagePlugin: { warning(msg: string) { warnings.push(msg) }, success() {}, error() {} } }
      if (name === '@/api/datasource') return api
      if (name === './connectorTypes') {
        const cache: any = {}
        runInNewContext(connectorTypesModule, { exports: cache, require: () => api })
        return cache
      }
      if (name === './gitConnectorKeys') {
        const keys: any = {}
        runInNewContext(gitConnectorKeysModule, { exports: keys })
        return keys
      }
      return { default: {} }
    },
    URL, console,
  })
  const component = exports.default
  component.render = () => null
  const renderer = createRenderer<any, any>({
    createElement: () => ({}), createText: () => ({}), createComment: () => ({}),
    insert() {}, remove() {}, setElementText() {}, setText() {}, patchProp() {},
    parentNode: () => null, nextSibling: () => null,
  })
  const instance = ref<any>()
  const app = renderer.createApp({ render: () => h(component, { ...props, ref: instance }) })
  app.mount({})
  props.visible = true
  await nextTick()
  const vm = instance.value
  async function replace(token = 'rotated-token') {
    vm.enterReplaceCredentials()
    vm.form.config.credentials = { base_url: 'https://gitlab.example.com', access_token: token }
    await nextTick()
  }
  return {
    vm, calls, warnings, replace, props, typesCalls: () => typesCalls,
    storedToken: () => storedToken, close: () => app.unmount(),
  }
}

test('rotated GitLab credentials are tested without updating the saved data source', async () => {
  const f = await fixture()
  try {
    await f.replace()
    await f.vm.testConnection()
    assert.equal(f.vm.testResult, 'success')
    assert.deepEqual(f.calls, [{ method: 'validateCredentials', args: ['gitlab', {
      base_url: 'https://gitlab.example.com', access_token: 'rotated-token',
    }] }])
    assert.equal(f.storedToken(), 'expired-token')
  } finally { f.close() }
})

test('Next tests the replacement and final save commits credentials before settings', async () => {
  const f = await fixture()
  try {
    await f.replace()
    await f.vm.nextStep()
    assert.equal(f.vm.step, 2)
    await f.vm.nextStep()
    assert.equal(f.vm.step, 3)
    await f.vm.handleSubmit()
    assert.deepEqual(f.calls.map(call => call.method), [
      'validateCredentials', 'putDataSourceCredentials', 'updateDataSource',
    ])
    assert.equal(f.storedToken(), 'rotated-token')
    assert.deepEqual(f.calls[2].args[1].config.credentials, {})
    assert.deepEqual(f.calls[2].args[1].config.settings, { projects: [{ project_id: '123', ref: '', paths: [] }] })
  } finally { f.close() }
})

test('invalid replacement stays on the credentials step and can be corrected', async () => {
  const f = await fixture()
  try {
    await f.replace('invalid-token')
    await f.vm.nextStep()
    assert.equal(f.vm.step, 1)
    assert.equal(f.vm.testResult, 'error')
    assert.match(f.vm.testErrorMsg, /401/)
    assert.equal(f.storedToken(), 'expired-token')
    await f.replace()
    await f.vm.nextStep()
    assert.equal(f.vm.step, 2)
  } finally { f.close() }
})

test('testing unchanged credentials still validates the stored token', async () => {
  const f = await fixture()
  try {
    await f.vm.testConnection()
    assert.equal(f.vm.testResult, 'error')
    assert.deepEqual(f.calls.map(call => call.method), ['updateDataSource', 'validateConnection'])
  } finally { f.close() }
})

test('an existing data source with no saved credentials tests the entered token', async () => {
  const f = await fixture({ configured: false })
  try {
    await f.replace()
    await f.vm.testConnection()
    assert.equal(f.vm.testResult, 'success')
    assert.deepEqual(f.calls.map(call => call.method), ['validateCredentials'])
    assert.equal(f.storedToken(), '')
  } finally { f.close() }
})

test('new GitLab data sources continue to test credentials without persistence', async () => {
  const f = await fixture({ create: true })
  try {
    f.vm.selectType(f.vm.connectorDefs.find((def: any) => def.type === 'gitlab'))
    await f.replace()
    await f.vm.testConnection()
    assert.equal(f.vm.testResult, 'success')
    assert.deepEqual(f.calls.map(call => call.method), ['validateCredentials'])
  } finally { f.close() }
})

test('saved GitHub repositories hydrate the shared git form', async () => {
  const f = await fixture({ type: 'github', settings: { repositories: [{ repository: 'o/r', ref: 'main', paths: ['docs'] }] } })
  try {
    assert.deepEqual(plain(f.vm.gitProjects), [{ project_id: 'o/r', ref: 'main', pathsText: 'docs' }])
    f.vm.syncGitProjectsToSettings()
    assert.deepEqual(plain(f.vm.form.config.settings), { repositories: [{ repository: 'o/r', ref: 'main', paths: ['docs'] }] })
  } finally { f.close() }
})

test('saved Bitbucket repositories hydrate the shared git form', async () => {
  const f = await fixture({ type: 'bitbucket', settings: { repositories: [{ repository: 'ws/r', ref: 'main', paths: ['docs'] }] } })
  try {
    assert.deepEqual(plain(f.vm.gitProjects), [{ project_id: 'ws/r', ref: 'main', pathsText: 'docs' }])
    f.vm.syncGitProjectsToSettings()
    assert.deepEqual(plain(f.vm.form.config.settings), { repositories: [{ repository: 'ws/r', ref: 'main', paths: ['docs'] }] })
    assert.equal(f.vm.gitLabelsKey, 'datasource.bitbucket')
  } finally { f.close() }
})

test('saved OneDrive and SharePoint public settings hydrate the credential form', async () => {
  const od = await fixture({ type: 'onedrive', settings: { user: 'alice@contoso.com' } })
  try {
    od.vm.enterReplaceCredentials()
    assert.equal(od.vm.form.config.credentials.user, 'alice@contoso.com')
    od.vm.form.config.credentials.user = 'bob@contoso.com'
    od.vm.syncPublicFieldsToSettings()
    assert.equal(od.vm.form.config.settings.user, 'bob@contoso.com')
  } finally { od.close() }
  const sp = await fixture({ type: 'sharepoint', settings: { site_url: 'https://contoso.sharepoint.com/sites/hr' } })
  try {
    sp.vm.enterReplaceCredentials()
    assert.equal(sp.vm.form.config.credentials.site_url, 'https://contoso.sharepoint.com/sites/hr')
    assert.deepEqual([...sp.vm.currentDef.fields.map((f: any) => f.key)], ['tenant_id', 'client_id', 'client_secret', 'site_url'])
  } finally { sp.close() }
})

test('Confluence public fields still round-trip through the table', async () => {
  const f = await fixture({ type: 'confluence', settings: { edition: 'cloud', base_url: 'https://c.atlassian.net', username: 'u' } })
  try {
    f.vm.enterReplaceCredentials()
    assert.equal(f.vm.form.config.credentials.base_url, 'https://c.atlassian.net')
    assert.equal(f.vm.form.config.credentials.edition, 'cloud')
  } finally { f.close() }
  const bare = await fixture({ type: 'confluence', settings: { base_url: 'https://wiki.example.com' } })
  try {
    bare.vm.enterReplaceCredentials()
    assert.equal(bare.vm.form.config.credentials.edition, 'server')
  } finally { bare.close() }
})

test('switching the git connector type resets the repository rows', async () => {
  const f = await fixture({ create: true })
  try {
    f.vm.selectType(f.vm.connectorDefs.find((def: any) => def.type === 'gitlab'))
    f.vm.gitProjects[0].project_id = '123'
    f.vm.syncGitProjectsToSettings()
    f.vm.selectType(f.vm.connectorDefs.find((def: any) => def.type === 'github'))
    assert.deepEqual(plain(f.vm.gitProjects), [{ project_id: '', ref: '', pathsText: '' }])
    assert.equal(f.vm.form.config.settings.projects, undefined)
    await f.replace()
    await f.vm.testConnection()
    assert.deepEqual(f.calls.map(call => call.method), ['validateCredentials'])
  } finally { f.close() }
})

test('the type picker offers only the connector types the deployment lists', async () => {
  const f = await fixture({ create: true })
  try {
    await flush()
    assert.deepEqual([...f.vm.pickerDefs.map((def: any) => def.type)], ['feishu', 'notion', 'confluence', 'dingtalk'])
    assert.ok(f.vm.connectorDefs.some((def: any) => def.type === 'gitlab'), 'every definition stays known for editing')
  } finally { f.close() }
})

test('the type picker stays in the loading state until the types reply lands', async () => {
  let reply!: () => void
  const f = await fixture({ create: true, typesReply: new Promise<void>(resolve => { reply = resolve }) })
  try {
    await flush()
    assert.equal(f.vm.offeredTypes, 'loading')
    reply()
    await flush()
    assert.deepEqual([...f.vm.pickerDefs.map((def: any) => def.type)], ['feishu', 'notion', 'confluence', 'dingtalk'])
    assert.deepEqual(f.warnings, [])
  } finally { f.close() }
})

test('a failed types request falls back to every card with one warning', async () => {
  const f = await fixture({ create: true, typesFail: true })
  try {
    await flush()
    assert.equal(f.vm.pickerDefs.length, f.vm.connectorDefs.length)
    assert.deepEqual(f.warnings, ['datasource.typesLoadFailed'])
  } finally { f.close() }
})

test('reopening the editor reuses the connector types', async () => {
  const f = await fixture({ create: true })
  try {
    await flush()
    f.props.visible = false
    await flush()
    f.props.visible = true
    await flush()
    assert.equal(f.typesCalls(), 1)
    assert.deepEqual([...f.vm.pickerDefs.map((def: any) => def.type)], ['feishu', 'notion', 'confluence', 'dingtalk'])
  } finally { f.close() }
})

test('a failed types request is retried on the next open', async () => {
  const f = await fixture({ create: true, typesFail: true })
  try {
    await flush()
    f.props.visible = false
    await flush()
    f.props.visible = true
    await flush()
    assert.equal(f.typesCalls(), 2)
    assert.deepEqual(f.warnings, ['datasource.typesLoadFailed', 'datasource.typesLoadFailed'])
  } finally { f.close() }
})

// Renders the dialog's real type-picker section against the component's state.
function renderPicker(vm: any) {
  const section = descriptor.template!.content.match(/<section v-if="step === 0"[\s\S]*?<\/section>/)![0]
  const { code, errors } = compileTemplate({ source: section, filename, id: 'picker-test' })
  assert.deepEqual(errors, [])
  const render: any = {}
  runInNewContext(ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText, { exports: render, require: () => require('vue') })
  return renderToString(h({
    render: render.render,
    setup: () => ({ step: 0, offeredTypes: vm.offeredTypes, pickerDefs: vm.pickerDefs, t: (key: string) => key, selectType() {} }),
  }))
}

test('the type picker shows one card per enabled type, and a hint when none is', async () => {
  const one = await fixture({ create: true, types: [
    { type: 'notion', capabilities: [] }, { type: 'feishu', capabilities: [], enabled: false },
  ] })
  try {
    await flush()
    const html = await renderPicker(one.vm)
    assert.equal(html.match(/class="ds-type-card/g)?.length, 1)
    assert.ok(html.includes('datasource.connector.notion'))
    assert.ok(!html.includes('datasource.noTypesEnabled'))
  } finally { one.close() }
  const none = await fixture({ create: true, types: [{ type: 'notion', capabilities: [], enabled: false }] })
  try {
    await flush()
    const html = await renderPicker(none.vm)
    assert.ok(!html.includes('ds-type-card'))
    assert.ok(html.includes('datasource.noTypesEnabled'))
  } finally { none.close() }
})

const seafileRepoA = '0f1e2d3c-4b5a-4968-8776-655443322110'
const seafileRepoB = 'ffffffff-0000-4000-8000-000000000001'

// A lazy Seafile tree: two libraries, one with a folder that holds a file.
const seafileResources = [
  { external_id: `${seafileRepoA}:/`, name: 'Docs', type: 'library', has_children: true },
  { external_id: `${seafileRepoB}:/`, name: 'Design', type: 'library', has_children: true },
  { external_id: `${seafileRepoA}:/guides`, name: 'guides', type: 'directory', parent_id: `${seafileRepoA}:/`, has_children: true },
  { external_id: `${seafileRepoA}:/guides/a.pdf`, name: 'a.pdf', type: 'file', parent_id: `${seafileRepoA}:/guides`, has_children: false },
]

// Opens a new Seafile data source on the picker step with the roots listed.
async function seafileFixture(resources = seafileResources) {
  const f = await fixture({ create: true, resources })
  f.vm.selectType(f.vm.connectorDefs.find((def: any) => def.type === 'seafile'))
  f.vm.form.config.credentials = { base_url: 'https://seafile.example.com', api_token: 'rotated-token' }
  f.vm.testResult = 'success'
  await f.vm.nextStep()
  await flush()
  return f
}

test('Seafile picker lists libraries lazily and shows the library icon', async () => {
  const f = await seafileFixture()
  try {
    assert.equal(f.vm.step, 2)
    assert.deepEqual(f.calls.map(call => call.method), ['listResourcesForConfig'])
    assert.deepEqual(f.calls[0].args, [{
      type: 'seafile', credentials: { base_url: 'https://seafile.example.com', api_token: 'rotated-token' },
      settings: {}, resource_ids: [], knowledge_base_id: 'kb-one',
    }, undefined])
    assert.deepEqual([...f.vm.resources].map((r: any) => r.external_id), [`${seafileRepoA}:/`, `${seafileRepoB}:/`])
    assert.equal(f.vm.resourceIconName(f.vm.resources[0]), 'root-list')
    assert.equal(f.vm.resourceTypeLabel('library'), 'datasource.resourceType.library')
    await f.vm.ensureChildrenLoaded(`${seafileRepoA}:/`)
    await f.vm.ensureChildrenLoaded(`${seafileRepoA}:/guides`)
    assert.equal(f.vm.resourceIconName(f.vm.resources.find((r: any) => r.name === 'guides')), 'folder')
    assert.equal(f.vm.resourceIconName(f.vm.resources.find((r: any) => r.name === 'a.pdf')), 'file')
  } finally { f.close() }
})

test('the create wizard persists nothing until Finish, which creates exactly once', async () => {
  const browsed = await seafileFixture()
  try {
    await browsed.vm.ensureChildrenLoaded(`${seafileRepoA}:/`)
    browsed.vm.visible = false
    await flush()
    assert.deepEqual(browsed.calls.map(call => call.method), ['listResourcesForConfig', 'listResourcesForConfig'])
    assert.equal(browsed.calls[1].args[1], `${seafileRepoA}:/`)
  } finally { browsed.close() }

  const finished = await seafileFixture()
  try {
    finished.vm.toggleResource(`${seafileRepoA}:/`)
    await finished.vm.nextStep()
    await finished.vm.handleSubmit()
    await flush()
    assert.deepEqual(finished.calls.map(call => call.method), ['listResourcesForConfig', 'createDataSource', 'triggerSync'])
    assert.deepEqual(finished.calls[1].args[0].config.resource_ids, [`${seafileRepoA}:/`])
    assert.equal(finished.calls[1].args[0].status, 'active')
  } finally { finished.close() }
})

test('Seafile selection stays within one library until it is cleared', async () => {
  const f = await seafileFixture()
  try {
    await f.vm.ensureChildrenLoaded(`${seafileRepoA}:/`)
    await f.vm.ensureChildrenLoaded(`${seafileRepoA}:/guides`)
    f.vm.toggleResource(`${seafileRepoA}:/guides/a.pdf`)
    f.vm.toggleResource(`${seafileRepoB}:/`)
    assert.deepEqual([...f.vm.selectedResourceIds], [`${seafileRepoA}:/guides/a.pdf`])
    assert.deepEqual(f.warnings, ['datasource.seafile.singleLibraryOnly'])
    // Clearing library A first lets the user pick library B before saving.
    f.vm.toggleResource(`${seafileRepoA}:/guides/a.pdf`)
    f.vm.toggleResource(`${seafileRepoB}:/`)
    assert.deepEqual([...f.vm.selectedResourceIds], [`${seafileRepoB}:/`])
    assert.equal(f.warnings.length, 1)
  } finally { f.close() }
})

test('Seafile requires a selection before the strategy step', async () => {
  const f = await seafileFixture()
  try {
    await f.vm.nextStep()
    assert.equal(f.vm.step, 2)
    assert.deepEqual(f.warnings, ['datasource.seafile.selectionRequired'])
    f.vm.toggleResource(`${seafileRepoA}:/`)
    await f.vm.nextStep()
    assert.equal(f.vm.step, 3)
  } finally { f.close() }
})

test('a vanished saved Seafile selection is cleared by unchecking its library', async () => {
  const f = await fixture({ resources: seafileResources, dataSource: {
    id: 'source-one', name: 'Seafile', type: 'seafile',
    credentials: { credentials: { configured: true } },
    config: { resource_ids: [`${seafileRepoA}:/guides/vanished.pdf`], settings: {} },
    sync_schedule: '0 0 */6 * * *', sync_mode: 'incremental',
    conflict_strategy: 'overwrite', sync_deletions: true,
  } })
  try {
    await f.vm.nextStep()
    await flush()
    assert.equal(f.vm.step, 2)
    assert.deepEqual([...f.vm.selectedResourceIds], [`${seafileRepoA}:/guides/vanished.pdf`])
    // The stale path is invisible, so library B is refused until A is cleared.
    f.vm.toggleResource(`${seafileRepoB}:/`)
    assert.deepEqual(f.warnings, ['datasource.seafile.singleLibraryOnly'])
    // Checking then unchecking library A sweeps the stale path with it.
    f.vm.toggleResource(`${seafileRepoA}:/`)
    f.vm.toggleResource(`${seafileRepoA}:/`)
    assert.deepEqual([...f.vm.selectedResourceIds], [])
    f.vm.toggleResource(`${seafileRepoB}:/`)
    assert.deepEqual([...f.vm.selectedResourceIds], [`${seafileRepoB}:/`])
  } finally { f.close() }
})

test('the single-library guard leaves Feishu and Lark Drive selections alone', async () => {
  for (const type of ['feishu_drive', 'lark_drive']) {
    const f = await fixture({ create: true })
    try {
      f.vm.selectType(f.vm.connectorDefs.find((def: any) => def.type === type))
      // Drive IDs are "folderToken:fileToken"; roots under two folders must
      // both stay selectable.
      f.vm.resources = [
        { external_id: 'folderA:fileA', name: 'A', type: 'file', has_children: false },
        { external_id: 'folderB:fileB', name: 'B', type: 'file', has_children: false },
      ]
      await nextTick()
      f.vm.toggleResource('folderA:fileA')
      f.vm.toggleResource('folderB:fileB')
      assert.deepEqual([...f.vm.selectedResourceIds].sort(), ['folderA:fileA', 'folderB:fileB'], type)
      assert.deepEqual(f.warnings, [], type)
    } finally { f.close() }
  }
})

test('a new Yuque data source adopts the TOC folder layout, but not the filter', async () => {
  const f = await fixture({ create: true })
  try {
    assert.equal(f.vm.form.config.settings.folder_mode, undefined)
    f.vm.selectType(f.vm.connectorDefs.find((def: any) => def.type === 'yuque'))
    assert.equal(f.vm.form.config.settings.folder_mode, 'toc')
    // The layout is a presentation choice; toc_only decides what may enter the
    // knowledge base, so a new source is deliberately left without it.
    assert.equal(f.vm.form.config.settings.toc_only, undefined)
    assert.equal(f.vm.yuqueTOCOnly, false)
  } finally { f.close() }
})

test('an existing Yuque data source reports its admission filter', async () => {
  const f = await fixture({ type: 'yuque', settings: { folder_mode: 'toc', toc_only: true } })
  try {
    assert.equal(f.vm.yuqueTOCOnly, true)
  } finally { f.close() }
})

test('an existing Yuque data source is never switched to the TOC layout', async () => {
  const f = await fixture({ type: 'yuque', settings: {} })
  try {
    // Opening a source created before this control existed must not inject
    // folder_mode: the connector default (flat) has to stand, otherwise editing
    // an unrelated field would silently re-file the whole knowledge base.
    assert.equal(f.vm.form.config.settings.folder_mode, undefined)
    assert.equal(f.vm.yuqueFolderMode, 'none')
  } finally { f.close() }
})

test('an existing Yuque data source on the TOC layout reports it', async () => {
  const f = await fixture({ type: 'yuque', settings: { folder_mode: 'toc' } })
  try {
    assert.equal(f.vm.yuqueFolderMode, 'toc')
  } finally { f.close() }
})

test('a DingTalk data source reports the uploaded-file switch, defaulting to off', async () => {
  const off = await fixture({ type: 'dingtalk', settings: {} })
  try {
    // The connector treats a missing key as false, so an existing source that
    // predates this control must render as off - and stay untouched.
    assert.equal(off.vm.dingtalkIncludeUploadedFiles, false)
    assert.equal(off.vm.form.config.settings.include_uploaded_files, undefined)
  } finally { off.close() }

  const on = await fixture({ type: 'dingtalk', settings: { include_uploaded_files: true } })
  try {
    assert.equal(on.vm.dingtalkIncludeUploadedFiles, true)
  } finally { on.close() }

  const explicitOff = await fixture({ type: 'dingtalk', settings: { include_uploaded_files: false } })
  try {
    assert.equal(explicitOff.vm.dingtalkIncludeUploadedFiles, false)
  } finally { explicitOff.close() }
})

test('toggling the DingTalk uploaded-file switch writes the settings key', async () => {
  const f = await fixture({ type: 'dingtalk', settings: {} })
  try {
    f.vm.dingtalkIncludeUploadedFiles = true
    assert.equal(f.vm.form.config.settings.include_uploaded_files, true)
    f.vm.dingtalkIncludeUploadedFiles = false
    assert.equal(f.vm.form.config.settings.include_uploaded_files, false)
    // The switch is scoped to DingTalk: no other connector's key is written.
    assert.equal(f.vm.form.config.settings.include_sheets, undefined)
  } finally { f.close() }
})

test('Cloud hierarchy limitation stays visible after an empty space expansion', async () => {
  const f = await fixture()
  try {
    f.vm.resources = [{
      external_id: 'space-1',
      name: 'Cloud space',
      type: 'space',
      has_children: true,
      metadata: { hierarchy_limitation: 'cloud_top_level_containers' },
    }]
    f.vm.expandedResourceIds = new Set(['space-1'])
    await nextTick()
    assert.equal(f.vm.visibleTree.some((row: any) => row.noticeAfter), true)

    f.vm.expandedResourceIds = new Set()
    f.vm.loadedChildrenIds = new Set(['space-1'])
    f.vm.resources = [{ ...f.vm.resources[0], has_children: false }]
    await nextTick()
    assert.equal(f.vm.visibleTree.some((row: any) => row.noticeAfter), true)
  } finally { f.close() }
})

function savedSource(type: string, resourceIds: string[], settings: Record<string, unknown> = {}) {
  return {
    id: 'source-one', name: 'Saved', type, credentials: { credentials: { configured: true } },
    config: { resource_ids: resourceIds, settings },
    sync_schedule: '0 0 */6 * * *', sync_mode: 'full', conflict_strategy: 'overwrite', sync_deletions: true,
  }
}

// Opens a saved data source and waits for the connector capabilities to load.
async function scopeFixture(dataSource: ReturnType<typeof savedSource>) {
  const f = await fixture({ dataSource })
  await flush()
  return f
}

test('dropping a saved resource with deletion sync on shows the scope notice', async () => {
  const f = await scopeFixture(savedSource('feishu', ['space-a', 'space-b']))
  try {
    assert.equal(f.vm.scopeNarrowed, false)
    f.vm.selectedResourceIds = ['space-a', 'space-c']
    assert.equal(f.vm.scopeNarrowed, true)
    f.vm.form.sync_deletions = false
    assert.equal(f.vm.scopeNarrowed, false)
  } finally { f.close() }
})

test('adding resources never shows the scope notice', async () => {
  const f = await scopeFixture(savedSource('confluence', ['space-a']))
  try {
    f.vm.selectedResourceIds = ['space-a', 'space-b']
    assert.equal(f.vm.scopeNarrowed, false)
  } finally { f.close() }
})

test('checking the parent of a saved resource widens the scope without the notice', async () => {
  const f = await scopeFixture(savedSource('feishu', ['page-child']))
  try {
    f.vm.resources = [
      { external_id: 'space-a', name: 'Space A', type: 'space', has_children: true },
      { external_id: 'page-child', name: 'Child', type: 'page', parent_id: 'space-a' },
      { external_id: 'space-b', name: 'Space B', type: 'space' },
    ]
    // The minimal cover set replaces the saved child with its parent.
    f.vm.selectedResourceIds = ['space-a']
    assert.equal(f.vm.scopeNarrowed, false)
    f.vm.selectedResourceIds = ['space-b']
    assert.equal(f.vm.scopeNarrowed, true)
  } finally { f.close() }
})

test('turning off DingTalk uploaded files shows the scope notice', async () => {
  const f = await scopeFixture(savedSource('dingtalk', ['ws-1'], { include_uploaded_files: true }))
  try {
    assert.equal(f.vm.scopeNarrowed, false)
    f.vm.dingtalkIncludeUploadedFiles = false
    assert.equal(f.vm.scopeNarrowed, true)
  } finally { f.close() }
})

test('a saved source of a type the deployment excludes keeps the scope notice', async () => {
  const f = await scopeFixture(savedSource('lark', ['space-a', 'space-b']))
  try {
    assert.ok(!f.vm.pickerDefs.some((def: any) => def.type === 'lark'), 'the excluded type leaves the picker')
    f.vm.selectedResourceIds = ['space-a']
    assert.equal(f.vm.scopeNarrowed, true)
  } finally { f.close() }
})

test('connectors that keep deselected items never show the scope notice', async () => {
  const f = await scopeFixture(savedSource('notion', ['page-a']))
  try {
    f.vm.selectedResourceIds = []
    assert.equal(f.vm.scopeNarrowed, false)
  } finally { f.close() }
})

test('Drive load errors map the server details.code to a hint', async () => {
  const f = await fixture({ create: true })
  try {
    const rejection = (code?: string, message = 'failed to list resources: feishu api error: status=403') =>
      ({ status: 502, message, error: { code: 1011, message, details: code ? { code } : undefined } })
    assert.equal(f.vm.classifyDriveLoadError(rejection('permission_denied')), 'datasource.drive.loadForbiddenHint')
    assert.equal(f.vm.classifyDriveLoadError(rejection('auth_failed')), 'datasource.drive.loadAuthHint')
    assert.equal(f.vm.classifyDriveLoadError(rejection('not_found')), 'datasource.drive.loadNotFoundHint')
    assert.equal(f.vm.classifyDriveLoadError(rejection('upstream_error', 'boom')), 'boom')
    assert.equal(f.vm.classifyDriveLoadError(rejection(undefined, '')), 'datasource.resourceLoadFailed')
  } finally { f.close() }
})

test('a feed on a new server is saved before the headers entered for it', async () => {
  const f = await fixture({ type: 'rss', settings: { feed_urls: 'https://a.example/feed' } })
  try {
    f.vm.form.config.settings.feed_urls = 'https://a.example/other'
    assert.equal(f.vm.feedServerAdded, false)
    f.vm.form.config.settings.feed_urls = 'https://a.example/feed\nhttps://b.example/feed'
    assert.equal(f.vm.feedServerAdded, true)
    assert.equal(f.vm.needsConnectionTest(), true)
    f.vm.enterReplaceCredentials()
    f.vm.rssAuthHeaders = [{ key: 'X-Key', value: 'new' }]
    await f.vm.loadResources()
    assert.equal(f.calls[0].method, 'listResourcesForConfig', 'the picker offers the unsaved feed')
    await f.vm.handleSubmit()
    assert.deepEqual(f.calls.slice(1).map(call => call.method), ['updateDataSource', 'putDataSourceCredentials'])
    assert.deepEqual(plain(f.calls[2].args[1]), { auth_headers: 'X-Key: new' })
  } finally { f.close() }
})

test('a feed URL without a scheme is refused before anything is saved', async () => {
  const f = await fixture({ type: 'rss', settings: { feed_urls: 'https://a.example/feed' } })
  try {
    for (const typo of ['b.example/feed', 'b.example:8080/feed']) {
      f.vm.form.config.settings.feed_urls = `https://a.example/feed\n${typo}`
      await f.vm.testConnection()
      assert.equal(f.calls.length, 0, 'the saved headers would be lost')
    }
    f.vm.form.config.settings.feed_urls = 'https://a.example/my feed.xml'
    assert.equal(f.vm.validateRssFeedUrls(), true)
  } finally { f.close() }
})
