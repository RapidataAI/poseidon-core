import assert from 'node:assert/strict';
import { readdirSync } from 'node:fs';
import { preview } from 'astro';
import { chromium } from 'playwright';

const base = (process.env.DOCS_BASE || '/').replace(/\/?$/, '/');
const routes = readdirSync('src/content/docs', { recursive: true })
  .filter((path) => /\.mdx?$/.test(path) && path !== 'index.mdx')
  .map((path) => path.replace(/\.mdx?$/, '/'));
const server = await preview({ server: { host: '127.0.0.1' }, logLevel: 'error' });
const origin = 'http://127.0.0.1:' + server.port + base;
const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH });
try {
  const page = await browser.newPage();
  page.setDefaultTimeout(6000);
  const errors = [];
  page.on('pageerror', (error) => errors.push(error.message));
  page.on('response', (r) => {
    if (r.status() >= 400) errors.push(r.url());
  });
  async function measureHeader(path) {
    await page.goto(origin + path);
    await page.evaluate(() => document.fonts.ready);
    return page.locator('header.header, .masthead > *, site-search [data-open-modal]').evaluateAll(
      (elements) => elements.map((el) => {
        const { x, y, width, height } = el.getBoundingClientRect();
        return [x, y, width, height];
      }),
    );
  }
  for (const width of [320, 390, 799, 800, 801, 1024, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    const docsHeader = await measureHeader('start/quickstart/');
    assert.deepEqual(await measureHeader(''), docsHeader, 'Header shift at ' + width);
    assert.ok(
      await page
        .locator('.masthead, site-search [data-open-modal]')
        .evaluateAll((elements) => elements.every((el) => el.scrollWidth <= el.clientWidth)),
      'Header overflow at ' + width,
    );
  }
  for (const width of [3440, 2560, 1440, 390]) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto(origin);
    await page.locator('.start').waitFor();
    assert.equal(await page.locator('h1').innerText(), 'Your agents.\nYour cluster.');
    assert.equal(await page.locator('h1').count(), 1);
    const hero = await page.locator('.sea').boundingBox();
    const actions = await page.locator('.actions').boundingBox();
    assert.equal(hero.width, width);
    assert.equal(hero.x, 0);
    let bottom = hero.y + hero.height;
    for (const band of await page.locator('.guide section, .guide footer').all()) {
      const box = await band.boundingBox();
      assert.deepEqual([box.x, box.width], [0, width], 'Homepage band stops short at ' + width);
      assert.ok(Math.abs(box.y - bottom) < 1, 'Gap between homepage bands at ' + width);
      bottom = box.y + box.height;
    }
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width);
    await page.locator('.sea').evaluate(async (el) => {
      const image = new Image();
      image.src = getComputedStyle(el).backgroundImage.slice(5, -2);
      await image.decode();
    });
    assert.ok(await page.locator('.actions').evaluate((el) => el.scrollWidth <= el.clientWidth));
    if (width > 760) {
      const art = await page.locator('.hero-content').boundingBox();
      if (width > 1000) assert.ok(Math.abs(art.height - art.width / 2) < 1);
      const tridentX = hero.width - art.width * 0.57;
      assert.ok(actions.x + actions.width < tridentX);
    } else assert.ok(actions.y + actions.height < hero.y + hero.height - width * 0.75);
    const investigation = page.locator('#voyage');
    const story = await investigation.innerText();
    for (const text of ['error-triage', '186 failed checkouts', 'coupon is null', '38 pricing tests passed']) {
      assert.ok(story.includes(text), text);
    }
    assert.ok(await investigation.evaluate((el) => el.scrollWidth <= el.clientWidth));

    const tour = page.locator('#dashboard');
    const regions = tour.getByRole('radio');
    await regions.first().focus();
    for (const [i, name] of ['Rollout plan', 'Needs you', 'Progress report'].entries()) {
      if (i) await page.keyboard.press('ArrowRight');
      assert.ok(await regions.nth(i).isChecked());
      assert.ok(
        (await tour.locator('figcaption').innerText()).toLowerCase().includes(name.toLowerCase()),
      );
      await tour.locator('img:visible').evaluate((img) => img.decode());
    }
    assert.ok(await tour.evaluate((el) => el.scrollWidth <= el.clientWidth));
    assert.equal(await page.locator('#team .ledger li').count(), 5);
    await page.context().grantPermissions(['clipboard-write', 'clipboard-read']);
    const setup = page.locator('#deployment');
    for (const [i, phrase] of ['locally on my machine', 'for my team'].entries()) {
      await setup.getByRole('radio').nth(i).check();
      const copy = setup.locator('[data-ps-copy]:visible');
      await copy.click();
      const copied = await page.evaluate(() => navigator.clipboard.readText());
      assert.equal(copied, await copy.getAttribute('data-ps-copy'));
      assert.ok(copied.includes(phrase));
      assert.ok(await setup.evaluate((el) => el.scrollWidth <= el.clientWidth));
    }
    assert.equal(await page.locator('#comparison tbody tr').count(), 6);
    if (width < 800) {
      const table = page.locator('#comparison [role=region]');
      await table.evaluate((el) => (el.scrollLeft = el.scrollWidth));
      assert.ok(await table.evaluate((el) => el.scrollLeft > 0));
    }
    for (const detail of await page.locator('#team details').all()) {
      await detail.locator('summary').click();
      assert.ok(await detail.locator('a').isVisible());
    }
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    const gap = await page.locator('.engraving footer').evaluate(
      (footer) => document.documentElement.scrollHeight - scrollY - footer.getBoundingClientRect().bottom,
    );
    assert.ok(Math.abs(gap) < 1, 'Space below homepage footer at ' + width);
    const plates = new Set();
    for (const route of routes) {
      await page.goto(origin + route);
      await page.evaluate(() => document.fonts.ready);
      assert.equal(await page.locator('h1').count(), 1, route);
      const chapter = page.locator('.chapter');
      assert.equal(await chapter.locator(':scope > :first-child').evaluate((el) => el.tagName), 'H1', route);
      assert.equal(await chapter.locator('h1 i, h1 em').count(), 0, route);
      const plate = chapter.locator('.plate');
      assert.ok(await plate.isVisible(), route);
      const blend = await plate.evaluate((el) => getComputedStyle(el).mixBlendMode);
      assert.equal(blend, 'multiply', route);
      plates.add(await plate.evaluate((el) => getComputedStyle(el).backgroundPosition));
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), route);
      assert.equal(await page.locator('.sidebar-content [aria-current=page]').count(), 1, route);
      assert.equal(await page.locator('.sea').count(), 0, route);
    }
    assert.equal(plates.size, 6);
    await page.goto(origin + 'start/quickstart/');
    if (width < 800) {
      await page.locator('.sl-menu-button').click();
      await page.locator('.sidebar-content [aria-current=page]').waitFor();
      await page.keyboard.press('Escape');
    }
    const prompt = page.locator('[data-ps-copy]').first();
    await page.context().grantPermissions(['clipboard-write', 'clipboard-read']);
    await prompt.click();
    assert.equal(
      await page.evaluate(() => navigator.clipboard.readText()),
      await prompt.getAttribute('data-ps-copy'),
    );
    await page.keyboard.press('/');
    await page.locator('dialog input').fill('vessel');
    await page.locator('dialog a[href*="vessels-and-chats"]').first().waitFor();
    await page.keyboard.press('Escape');

    await page.locator('dialog').waitFor({ state: 'hidden' });
    await page.locator('[data-ps-theme-toggle]').click();
    await page.reload();
    await page.locator('html[data-theme=dark] .plate').waitFor();
    assert.equal(
      await page.locator('.plate').evaluate((el) => getComputedStyle(el).mixBlendMode),
      'screen',
    );
    await page.goto(origin);
    assert.equal(
      await page.locator('#comparison table').evaluate((el) => getComputedStyle(el).backgroundColor),
      'rgb(255, 242, 223)',
      'The homepage keeps its paper palette in dark mode',
    );
    await page.locator('[data-ps-theme-toggle]').click();
  }
  const staticPage = await browser.newPage({
    javaScriptEnabled: false,
    viewport: { width: 320, height: 800 },
  });
  for (const [route, count] of Object.entries({
    'start/how-it-works/': 2,
    'concepts/fleets-and-splits/': 1,
    'concepts/vessels-and-chats/': 1,
    'concepts/identity-and-access/': 1,
    'concepts/write-runs/': 2,
    'reference/security-and-architecture/': 1,
  })) {
    await staticPage.goto(origin + route);
    const diagrams = staticPage.locator('[data-plate]');
    assert.equal(await diagrams.count(), count, route);
    for (const diagram of await diagrams.all()) {
      assert.ok(await diagram.isVisible(), route);
      assert.ok(await diagram.evaluate((el) => el.scrollWidth <= el.clientWidth), route);
      assert.equal(await diagram.locator('li strong').count(), 3, route);
    }
  }
  assert.deepEqual(errors, []);
  console.log('Verified Engraving on the homepage and ' + routes.length + ' articles.');
} finally {
  await browser.close();
  await server.stop();
}
