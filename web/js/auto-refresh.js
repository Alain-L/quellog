// Auto-refresh of a report that `quellog --follow --html` rewrites every
// cycle: the page reloads at the cycle interval and comes back to where it
// was scrolled. A hidden tab does not reload; it does when shown again.

const SCROLL_KEY = 'quellog-scroll:';

// fmtInterval renders the interval for the footer: 30s, 5m, 1h.
export function fmtInterval(seconds) {
    if (seconds % 3600 === 0) return (seconds / 3600) + 'h';
    if (seconds % 60 === 0) return (seconds / 60) + 'm';
    return seconds + 's';
}

// startAutoRefresh restores the scroll position saved by the previous load,
// then reloads every `seconds`, calling beforeReload first if given (a split
// report notes its period). Does nothing when seconds is not set (a report
// written outside --follow). Returns whether it started.
export function startAutoRefresh(seconds, win = window, beforeReload = null) {
    if (!(seconds > 0)) return false;
    const key = SCROLL_KEY + win.location.pathname;
    const saved = win.sessionStorage.getItem(key);
    if (saved !== null) {
        win.sessionStorage.removeItem(key);
        win.scrollTo(0, Number(saved) || 0);
    }
    const reload = () => {
        if (beforeReload) beforeReload(win);
        win.sessionStorage.setItem(key, String(Math.round(win.scrollY)));
        win.location.reload();
    };
    let due = false;
    win.setInterval(() => {
        if (win.document.hidden) due = true;
        else reload();
    }, seconds * 1000);
    win.document.addEventListener('visibilitychange', () => {
        if (due && !win.document.hidden) reload();
    });
    const footer = win.document.getElementById('quellog-version');
    if (footer) footer.textContent += ' · auto-refresh every ' + fmtInterval(seconds);
    return true;
}
