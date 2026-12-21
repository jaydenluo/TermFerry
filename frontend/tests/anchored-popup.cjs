const assert = require('node:assert/strict');

async function assertAnchoredPopup(trigger, popup, following, before) {
  const page = trigger.page();
  const viewport = page.viewportSize();
  const [anchor, panel] = await Promise.all([trigger.boundingBox(), popup.boundingBox()]);
  assert.ok(anchor && panel && panel.height > 0, 'trigger and popup are visible');
  assert.ok(panel.y >= anchor.y + anchor.height - 1 || panel.y + panel.height <= anchor.y + 1,
    JSON.stringify({ anchor, panel }));
  assert.ok(panel.x >= 0 && panel.y >= 0 && panel.x + panel.width <= viewport.width + 1 &&
    panel.y + panel.height <= viewport.height + 1, JSON.stringify({ panel, viewport }));
  if (following) {
    const after = await following.boundingBox();
    assert.ok(after && before && ['x', 'y', 'width', 'height'].every(key => Math.abs(after[key] - before[key]) <= 2),
      'expanding the popup preserves the following control position ' + JSON.stringify({ before, after }));
  }
  await trigger.click({ trial: true });
}

module.exports = { assertAnchoredPopup };
