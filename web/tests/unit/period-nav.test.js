// Unit tests for web/js/period-nav.js — the period a split report rewritten
// by --follow opens on after a reload, on a fake window.

import { describe, it, before } from 'node:test';
import assert from 'node:assert/strict';

const store = new Map();
const win = {
    REPORT_PERIODS: [{ label: '2026-12-07' }, { label: '2026-12-08' }, { label: '2026-12-09' }],
    location: { pathname: '/report.html' },
    sessionStorage: {
        getItem: k => (store.has(k) ? store.get(k) : null),
        setItem: (k, v) => store.set(k, v),
        removeItem: k => store.delete(k),
    },
};
let nav;

before(async () => {
    globalThis.window = {};
    nav = await import('../../js/period-nav.js');
});

describe('followPeriodIndex', () => {
    it('opens on the latest period by default', () => {
        assert.equal(nav.followPeriodIndex(win), 2);
    });

    it('opens again on the period read before the reload', () => {
        store.set('quellog-period:/report.html', '2026-12-08');
        assert.equal(nav.followPeriodIndex(win), 1);
        assert.equal(store.size, 0);
    });

    it('falls back on the latest when that period is gone', () => {
        store.set('quellog-period:/report.html', '2026-11-29');
        assert.equal(nav.followPeriodIndex(win), 2);
    });
});

describe('rememberPeriod', () => {
    it('remembers the latest as the latest, so a new day shows up', () => {
        // Nothing shown yet: the navigator stands on index 0, not the latest.
        nav.rememberPeriod(win);
        assert.equal(store.get('quellog-period:/report.html'), '2026-12-07');
        win.REPORT_PERIODS = [{ label: '2026-12-07' }];
        nav.rememberPeriod(win);
        assert.equal(store.get('quellog-period:/report.html'), '');
    });
});
