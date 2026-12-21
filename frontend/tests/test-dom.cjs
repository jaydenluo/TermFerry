const { JSDOM } = require('jsdom');
const { TextDecoder, TextEncoder } = require('node:util');

function testDOM(html, options) {
  return new JSDOM(html, {
    ...options,
    beforeParse(window) {
      window.TextEncoder ??= TextEncoder;
      window.TextDecoder ??= TextDecoder;
      options.beforeParse?.(window);
    },
  });
}

module.exports = { testDOM };
