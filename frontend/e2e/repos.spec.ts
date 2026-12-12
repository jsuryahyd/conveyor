import {expect, test} from '@playwright/test'
import {TASKS} from './mock'

// Own mock (not mockWails): needs ListRepos + GetSettings. Screenshots land in e2e/shots (see PR description).
const REPOS = Array.from({length: 14}, (_, i) => ({
    id: i + 1, name: ['conveyor', 'pos', 'ordering', 'insights', 'accounts', 'backoffice', 'loyalty', 'trail', 'design', 'gitops', 'kb', 'wingman', 'mobile', 'web'][i],
    path: `/Users/me/work/repo-${i + 1}`, default_branch: 'main', setup_script: i % 3 === 0 ? 'direnv allow . && direnv exec . true' : '', check_command: i % 2 === 0 ? 'make test' : '',
}))

test('repos tab: add on top, cards, local search keeps edits', async ({page}) => {
    await page.addInitScript(([tasks, repos]) => {
        const fixed: Record<string, unknown> = {ListTasks: tasks, ListRepos: repos, GetSettings: {}, GetPromptDefaults: {}, ShellPATHError: '', DispatcherState: '', AppVersion: 'test', Home: '/home'}
        ;(window as any).go = {ui: {App: new Proxy({}, {get: (_, n: string) => async () => (n in fixed ? fixed[n] : [])})}}
        ;(window as any).runtime = new Proxy({}, {get: (_, n: string) => (n === 'EventsOnMultiple' ? () => () => {} : () => {})})
    }, [TASKS, REPOS] as const)
    await page.setViewportSize({width: 1280, height: 800})
    await page.goto('/')
    await page.getByText('First task').waitFor()
    await page.getByRole('link', {name: /Settings/}).or(page.getByText('Settings', {exact: true})).first().click()
    await page.getByRole('tab', {name: 'Repos'}).click()
    await expect(page.getByLabel('Search repos')).toBeVisible()
    // Add form stays visible without scrolling even with 14 repos.
    await expect(page.getByLabel('Repo path')).toBeInViewport()
    await page.screenshot({path: 'e2e/shots/repos-list.png'})

    // Unsaved edit survives filtering away and back.
    const check = page.getByPlaceholder('make test').nth(1)
    await check.fill('make lint')
    await page.getByLabel('Search repos').fill('trail')
    await expect(page.getByText('/Users/me/work/repo-8')).toBeVisible()
    await expect(page.getByText('/Users/me/work/repo-1', {exact: true})).toBeHidden()
    await page.screenshot({path: 'e2e/shots/repos-search.png'})
    await page.getByLabel('Search repos').fill('zzz')
    await expect(page.getByText('No repos match')).toBeVisible()
    await page.getByLabel('Search repos').fill('')
    await expect(check).toHaveValue('make lint')
})
