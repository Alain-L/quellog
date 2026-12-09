// Unit tests for web/js/auto-refresh.js — the reload of a report rewritten by
// `quellog --follow --html`, on a fake window: scroll saved before a reload
// and restored after it, no reload while the tab is hidden.

import { describe, it } from 'node:test';
import assert from 'node:assert/strict';

import { startAutoRefresh, fmtInterval } from '../../js/auto-refresh.js';

function fakeWindow({ hidden = false } = {}) {
    const store = new Map();
    const listeners = {};
    const footer = { textContent: 'quellog 0.15.0' };
    const win = {
        reloads: 0,
        scrollY: 0,
        ticks: [],
        footer,
        location: { pathname: '/reports/quellog.html', reload() { win.reloads++; } },
        sessionStorage: {
            getItem: k => (store.has(k) ? store.get(k) : null),
            setItem: (k, v) => store.set(k, v),
            removeItem: k => store.delete(k),
        },
        scrollTo(x, y) { win.scrollY = y; },
        setInterval(fn, ms) { win.ticks.push({ fn, ms }); },
        document: {
            hidden,
            addEventListener: (ev, fn) => { listeners[ev] = fn; },
            getElementById: id => (id === 'quellog-version' ? footer : null),
        },
        fire: ev => listeners[ev]?.(),
    };
    return win;
}

describe('startAutoRefresh', () => {
    it('does nothing outside --follow', () => {
        const win = fakeWindow();
        assert.equal(startAutoRefresh(undefined, win), false);
        assert.equal(startAutoRefresh(0, win), false);
        assert.equal(win.ticks.length, 0);
        assert.equal(win.footer.textContent, 'quellog 0.15.0');
    });

    it('reloads at the interval and comes back where it was scrolled', () => {
        const win = fakeWindow();
        assert.equal(startAutoRefresh(300, win), true);
        assert.equal(win.ticks[0].ms, 300000);
        assert.equal(win.footer.textContent, 'quellog 0.15.0 · auto-refresh every 5m');

        win.scrollY = 1234.4;
        win.ticks[0].fn();
        assert.equal(win.reloads, 1);

        // The reloaded page, same session.
        win.scrollY = 0;
        win.ticks = [];
        startAutoRefresh(300, win);
        assert.equal(win.scrollY, 1234);
    });

    it('waits for a hidden tab to be shown', () => {
        const win = fakeWindow({ hidden: true });
        startAutoRefresh(30, win);
        win.ticks[0].fn();
        assert.equal(win.reloads, 0);
        win.document.hidden = false;
        win.fire('visibilitychange');
        assert.equal(win.reloads, 1);
    });
});

describe('fmtInterval', () => {
    it('picks the largest whole unit', () => {
        assert.equal(fmtInterval(30), '30s');
        assert.equal(fmtInterval(90), '90s');
        assert.equal(fmtInterval(300), '5m');
        assert.equal(fmtInterval(3600), '1h');
    });
});
