/**
 * Renders the repository's 1280x640 social preview, `docs/screenshots/social-preview.png`: the
 * name and tagline above the demo video's first dashboard frame (`social-preview.html`), so it
 * shows only the example.com demo catalog. Upload it by hand under the repository's Settings,
 * General, Social preview; GitHub has no API for it.
 *
 *   deno run -A --config media/demo/recipe/deno.json media/demo/recipe/social-preview.ts
 */
import { chromium } from "playwright"

const here = new URL(".", import.meta.url)
const browser = await chromium.launch()
try {
  const page = await browser.newPage({ viewport: { width: 1280, height: 640 } })
  await page.goto(new URL("social-preview.html", here).href)
  await page.evaluate(async () => {
    const video = document.querySelector("video")!
    if (video.readyState < 1) await new Promise((done) => (video.onloadedmetadata = done))
    video.currentTime = 2.6
    await new Promise((done) => (video.onseeked = done))
    await document.fonts.ready
  })
  await page.screenshot({
    path: new URL("../../../docs/screenshots/social-preview.png", here).pathname,
  })
} finally {
  await browser.close()
}
