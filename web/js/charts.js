// Chart creation and management for quellog web app
// Uses uPlot library for interactive time-series charts

import { safeMax, safeMin, fmt } from './utils.js';
import { fmtAxisMB, fmtBytesFull, fmtBytesPrecise, fmtBytesShort, parseSizeToBytes } from './format.js';
import {
    binTimestamps, binDurations, binCombinedData, binTempFilesData,
    binConcurrentSessions, binCheckpointsByType
} from './binning.js';
import { charts, chartIntervalMap, defaultInterval } from './state.js';

// Store chart data for re-creation and modal expansion
export const chartData = new Map();

// Drop all stored chart data. Companion to state.js clearAllCharts(), which
// cannot reach this module-local map (import direction).
export function clearChartData() {
    chartData.clear();
}

// Shared x-axis tick formatting for time series. Shows HH:MM, and adds a short
// date ("3 Jan") on the first tick of each day — but only when the visible span
// is multi-day, so single-day charts are unchanged. timeAxisSize reserves the
// extra height for the date line in that case. Both read the live x-scale so
// they stay correct on zoom.
function timeAxisMultiDay(u) {
    const xs = u && u.scales && u.scales.x;
    return !!(xs && xs.max != null && xs.min != null && (xs.max - xs.min) > 86400);
}
// axisTimeOpts adds seconds to the tick format only when two ticks would
// otherwise read alike. A pooler series steps by stats_period -- often
// one second -- so hour:minute repeats itself and dates nothing, while a
// series spread over minutes keeps the shorter format it already had.
function axisTimeOpts(vals) {
    const base = { hour: '2-digit', minute: '2-digit', hour12: false };
    for (let i = 1; i < vals.length; i++) {
        if (Math.floor(vals[i] / 60) === Math.floor(vals[i - 1] / 60)) {
            return { ...base, second: '2-digit' };
        }
    }
    return base;
}

function timeAxisValues(u, vals) {
    const multiDay = timeAxisMultiDay(u);
    const opts = axisTimeOpts(vals);
    return vals.map((v, i) => {
        const d = new Date(v * 1000);
        const time = d.toLocaleTimeString('en-US', opts);
        if (!multiDay) return time;
        const prevDay = i > 0 ? new Date(vals[i - 1] * 1000).getDate() : -1;
        if (i === 0 || d.getDate() !== prevDay) {
            return time + '\n' + d.toLocaleDateString('en-US', { day: 'numeric', month: 'short' });
        }
        return time;
    });
}
// UTC variant of timeAxisValues: used when the caller feeds wall-clock-as-UTC
// epochs (e.g. the event modal sparkline, shifted by the log's offset) so the
// axis reads in the log's own clock — matching the modal's First/Last-seen
// cards and the section tables — regardless of the viewer's timezone.
function timeAxisValuesUTC(u, vals) {
    const multiDay = timeAxisMultiDay(u);
    return vals.map((v, i) => {
        const d = new Date(v * 1000);
        const time = d.toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', hour12: false, timeZone: 'UTC' });
        if (!multiDay) return time;
        const prevDay = i > 0 ? new Date(vals[i - 1] * 1000).getUTCDate() : -1;
        if (i === 0 || d.getUTCDate() !== prevDay) {
            return time + '\n' + d.toLocaleDateString('en-US', { day: 'numeric', month: 'short', timeZone: 'UTC' });
        }
        return time;
    });
}

function timeAxisSize(u) { return timeAxisMultiDay(u) ? 36 : 20; }

// Modal state (local to charts module)
let modalChart = null;
let modalChartId = null;
let modalInterval = 0;  // 0 = Auto

// Bind double-click on a chart's overlay to a reset callback. uPlot's built-in
// dblclick calls setScale('x', { min: null, max: null }), which auto-fits to
// the *current* data — but our charts re-bin the data on zoom, so the data
// extent equals the zoomed range and the built-in "reset" stays zoomed. We
// install our handler in capture phase and stop propagation so uPlot's never
// runs.
function bindDblclickReset(chart, resetFn) {
    chart.over.addEventListener('dblclick', (e) => {
        e.preventDefault();
        e.stopImmediatePropagation();
        resetFn();
    }, true);
}

// Global tooltip plugin for uPlot charts
export function tooltipPlugin(opts = {}) {
    let tooltip = null;
    return {
        hooks: {
            init: u => {
                tooltip = document.createElement('div');
                tooltip.className = 'chart-tooltip';
                tooltip.style.display = 'none';
                u.over.appendChild(tooltip);
            },
            setCursor: u => {
                // Skip during re-sampling
                if (u._resampling) { tooltip.style.display = 'none'; return; }
                const { idx } = u.cursor;
                const data0 = u.data[0];
                const data1 = u.data[1];
                if (idx == null || !data0 || idx < 0 || idx >= data0.length) {
                    tooltip.style.display = 'none';
                    return;
                }
                const x = data0[idx];
                const y = data1[idx];
                if (x === undefined || y === undefined || !Number.isFinite(x)) {
                    tooltip.style.display = 'none';
                    return;
                }
                const d = new Date(x * 1000);
                const timeStr = d.toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', hour12: false, ...(opts.utc && { timeZone: 'UTC' }) });
                tooltip.innerHTML = `${timeStr} · ${y} events`;
                const left = u.valToPos(x, 'x');
                const top = u.valToPos(y, 'y');
                tooltip.style.display = 'block';
                tooltip.style.left = Math.min(left, u.over.clientWidth - 100) + 'px';
                tooltip.style.top = Math.max(0, top - 40) + 'px';
            }
        }
    };
}

// Create stacked bar chart for checkpoints (time=blue, xlog=orange, other=gray)
export function createCheckpointChart(containerId, data, options = {}) {
    const container = document.getElementById(containerId);
    if (!container || !data?.all || data.all.length === 0) return null;

    // Clear previous chart
    if (charts.has(containerId)) {
        const prev = charts.get(containerId);
        prev._ro?.disconnect();
        prev.destroy();
        charts.delete(containerId);
    }
    container.innerHTML = '';

    // Parse all timestamps for range calculation
    const allTimes = data.all.map(t => new Date(t).getTime() / 1000).filter(t => !isNaN(t)).sort((a, b) => a - b);
    if (allTimes.length === 0) return null;

    // Parse type-specific timestamps
    const typeData = {
        time: (data.types?.time || []).map(t => new Date(t).getTime() / 1000).filter(t => !isNaN(t)),
        wal: (data.types?.wal || []).map(t => new Date(t).getTime() / 1000).filter(t => !isNaN(t)),
        other: (data.types?.other || []).map(t => new Date(t).getTime() / 1000).filter(t => !isNaN(t))
    };

    const [minT, maxT] = periodSpan(allTimes[0], allTimes[allTimes.length - 1]);
    const interval = options.interval !== undefined ? options.interval : (chartIntervalMap.get(containerId) ?? defaultInterval);

    // Initial binning
    const { xData, series } = binCheckpointsByType(typeData, minT, maxT, interval);

    // Colors for checkpoint types
    const colors = {
        time: getComputedStyle(document.documentElement).getPropertyValue('--chart-bar').trim() || '#5a9bd5',
        wal: getComputedStyle(document.documentElement).getPropertyValue('--accent').trim() || '#f47920',
        other: '#909399' // gray
    };

    // Tooltip plugin for stacked bars
    const tooltip = document.createElement('div');
    tooltip.className = 'chart-tooltip';
    tooltip.style.cssText = 'position:absolute;display:none;padding:6px 10px;background:var(--bg);border:1px solid var(--border);border-radius:4px;font-size:12px;pointer-events:none;z-index:100;white-space:nowrap;box-shadow:0 2px 8px rgba(0,0,0,0.15);';

    const checkpointTooltipPlugin = () => ({
        hooks: {
            init: u => {
                u.root.querySelector('.u-over').appendChild(tooltip);
            },
            setCursor: u => {
                if (u._resampling) { tooltip.style.display = 'none'; return; }
                const { idx, left, top } = u.cursor;
                const data0 = u.data[0];
                if (idx == null || !data0 || idx < 0 || idx >= data0.length) {
                    tooltip.style.display = 'none';
                    return;
                }
                const x = data0[idx];
                if (x === undefined || !Number.isFinite(x)) {
                    tooltip.style.display = 'none';
                    return;
                }
                const timeVal = u.data[1][idx] || 0;
                const xlogVal = u.data[2][idx] || 0;
                const otherVal = u.data[3][idx] || 0;
                const total = timeVal + xlogVal + otherVal;
                if (total === 0) {
                    tooltip.style.display = 'none';
                    return;
                }
                const d = new Date(x * 1000);
                const timeStr = d.toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', hour12: false });
                let parts = [];
                if (timeVal > 0) parts.push(`<span style="color:${colors.time}">${timeVal} timed</span>`);
                if (xlogVal > 0) parts.push(`<span style="color:${colors.wal}">${xlogVal} WAL</span>`);
                const otherLabel = data.warningsOnly ? 'warning' : 'other';
                if (otherVal > 0) parts.push(`<span style="color:${colors.other}">${otherVal} ${otherLabel}</span>`);
                tooltip.innerHTML = `<strong>${timeStr}</strong><br>${parts.join(' · ')}`;
                tooltip.style.display = 'block';
                const ttWidth = tooltip.offsetWidth;
                const ttHeight = tooltip.offsetHeight;
                const chartWidth = u.bbox.width;
                let ttLeft = left - ttWidth / 2;
                if (ttLeft < 0) ttLeft = 0;
                if (ttLeft + ttWidth > chartWidth) ttLeft = chartWidth - ttWidth;
                tooltip.style.left = ttLeft + 'px';
                tooltip.style.top = (top - ttHeight - 10) + 'px';
            }
        }
    });

    const opts = {
        width: container.clientWidth || 300,
        height: options.height || 120,
        cursor: { drag: { x: true, y: false, setScale: true }, bind: { dblclick: () => null } },
        select: { show: true },
        legend: { show: false },
        scales: {
            x: { time: true },
            y: { range: (u, min, max) => [0, Math.max(Math.ceil(max), 2)] }
        },
        axes: [
            {
                stroke: getComputedStyle(document.documentElement).getPropertyValue('--text').trim(),
                grid: { show: false },
                ticks: { show: false },
                values: timeAxisValues,
                size: timeAxisSize,
                font: '10px system-ui'
            },
            {
                stroke: getComputedStyle(document.documentElement).getPropertyValue('--text').trim(),
                grid: { show: false },
                ticks: { show: false },
                size: 30,
                font: '10px system-ui',
                incrs: [1, 2, 5, 10, 20, 50, 100],
                values: (u, vals) => vals.map(v => Number.isInteger(v) ? v : '')
            }
        ],
        series: [
            {},
            { fill: 'transparent', stroke: 'transparent', width: 0, points: { show: false }, paths: () => null },
            { fill: 'transparent', stroke: 'transparent', width: 0, points: { show: false }, paths: () => null },
            { fill: 'transparent', stroke: 'transparent', width: 0, points: { show: false }, paths: () => null }
        ],
        plugins: [checkpointTooltipPlugin()],
        hooks: {
            draw: [u => {
                const ctx = u.ctx;
                const xd = u.data[0];
                const timeSeries = u.data[1];
                const xlogSeries = u.data[2];
                const otherSeries = u.data[3];
                const barWidth = Math.max(2, (u.bbox.width / xd.length) * 0.75);
                const radius = Math.min(3, barWidth / 3);
                const y0 = u.valToPos(0, 'y', true);

                // Draw stacked bars: other (bottom), xlog (middle), time (top)
                for (let i = 0; i < xd.length; i++) {
                    const x = u.valToPos(xd[i], 'x', true);
                    let yBottom = y0;

                    // Draw other (bottom)
                    const otherVal = otherSeries[i] || 0;
                    if (otherVal > 0) {
                        const yTop = u.valToPos(otherVal, 'y', true);
                        const h = yBottom - yTop;
                        ctx.fillStyle = colors.other;
                        ctx.fillRect(x - barWidth/2, yTop, barWidth, h);
                        yBottom = yTop;
                    }

                    // Draw xlog (middle)
                    const xlogVal = xlogSeries[i] || 0;
                    if (xlogVal > 0) {
                        const yTop = yBottom - (y0 - u.valToPos(xlogVal, 'y', true));
                        const h = yBottom - yTop;
                        ctx.fillStyle = colors.wal;
                        ctx.fillRect(x - barWidth/2, yTop, barWidth, h);
                        yBottom = yTop;
                    }

                    // Draw time (top) with rounded corners
                    const timeVal = timeSeries[i] || 0;
                    if (timeVal > 0) {
                        const yTop = yBottom - (y0 - u.valToPos(timeVal, 'y', true));
                        const h = yBottom - yTop;
                        ctx.fillStyle = colors.time;
                        ctx.beginPath();
                        ctx.moveTo(x - barWidth/2, yBottom);
                        ctx.lineTo(x - barWidth/2, yTop + radius);
                        ctx.quadraticCurveTo(x - barWidth/2, yTop, x - barWidth/2 + radius, yTop);
                        ctx.lineTo(x + barWidth/2 - radius, yTop);
                        ctx.quadraticCurveTo(x + barWidth/2, yTop, x + barWidth/2, yTop + radius);
                        ctx.lineTo(x + barWidth/2, yBottom);
                        ctx.closePath();
                        ctx.fill();
                    } else if (xlogVal > 0 || otherVal > 0) {
                        // Round top of highest visible segment
                        // Already drawn with fillRect, so add rounded corners
                    }
                }
            }],
            setScale: [u => {
                if (!u._typeData || u._resampling) return;
                const xScale = u.scales.x;
                const newMin = xScale.min;
                const newMax = xScale.max;
                if (newMin == null || newMax == null) return;

                const rangeChanged = !u._lastRange || Math.abs(u._lastRange[0] - newMin) > 1 || Math.abs(u._lastRange[1] - newMax) > 1;
                if (rangeChanged) {
                    u._lastRange = [newMin, newMax];
                    const { xData: newX, series: newSeries } = binCheckpointsByType(u._typeData, newMin, newMax, u._interval);
                    u._resampling = true;
                    u.setData([newX, newSeries.time, newSeries.wal, newSeries.other], false);
                    u._resampling = false;
                    // Force batch/commit cycle to reset cursor state
                    u.batch(() => {
                        u.setScale('x', { min: newMin, max: newMax });
                    });
                }
            }]
        }
    };

    const chart = new uPlot(opts, [xData, series.time, series.wal, series.other], container);
    charts.set(containerId, chart);
    bindDblclickReset(chart, () => resetChartZoom(containerId));

    // Store data for re-sampling
    chart._typeData = typeData;
    chart._interval = interval;
    chart._originalXRange = [minT, maxT];
    chart._lastRange = null;
    chart.setScale('x', { min: minT, max: maxT });

    // Handle resize
    const resizeObserver = new ResizeObserver(() => {
        if (container.clientWidth > 0) {
            chart.setSize({ width: container.clientWidth, height: opts.height });
        }
    });
    resizeObserver.observe(container);
    chart._ro = resizeObserver;

    return chart;
}

// Create WAL distance vs estimate chart (bars + dashed line)
export function createWALDistanceChart(containerId, data, options = {}) {
    const container = document.getElementById(containerId);
    if (!container || !data?.distances || data.distances.length === 0) return null;

    if (charts.has(containerId)) {
        const prev = charts.get(containerId);
        prev._ro?.disconnect();
        prev.destroy();
        charts.delete(containerId);
    }
    container.innerHTML = '';

    // Parse data: timestamps, distance (MB), estimate (MB)
    const points = data.distances
        .map(d => ({
            t: new Date(d.timestamp).getTime() / 1000,
            dist: d.distance_kb / 1024,
            est: d.estimate_kb / 1024
        }))
        .filter(p => !isNaN(p.t))
        .sort((a, b) => a.t - b.t);

    if (points.length === 0) return null;

    const xData = new Float64Array(points.map(p => p.t));
    const distData = new Float64Array(points.map(p => p.dist));
    const estData = new Float64Array(points.map(p => p.est));

    const barColor = getComputedStyle(document.documentElement).getPropertyValue('--chart-bar').trim() || '#5a9bd5';
    const estColor = getComputedStyle(document.documentElement).getPropertyValue('--accent').trim() || '#f47920';

    // Parse warning timestamps for pink background bands
    const warningTimes = (data.warnings || [])
        .map(t => new Date(t).getTime() / 1000)
        .filter(t => !isNaN(t))
        .sort((a, b) => a - b);

    // Tooltip
    const tooltip = document.createElement('div');
    tooltip.className = 'chart-tooltip';

    const tooltipPlugin = () => ({
        hooks: {
            init: u => { u.root.querySelector('.u-over').appendChild(tooltip); },
            setCursor: u => {
                const { idx, left, top } = u.cursor;
                if (idx == null || idx < 0 || idx >= u.data[0].length) {
                    tooltip.style.display = 'none';
                    return;
                }
                const dist = u.data[1][idx] || 0;
                const est = u.data[2][idx] || 0;
                if (dist === 0 && est === 0) {
                    tooltip.style.display = 'none';
                    return;
                }
                const d = new Date(u.data[0][idx] * 1000);
                const timeStr = d.toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', hour12: false });
                tooltip.innerHTML = `<strong>${timeStr}</strong><br>` +
                    `<span style="color:${barColor}">distance: ${dist.toFixed(1)} MB</span><br>` +
                    `<span style="color:${estColor}">estimate: ${est.toFixed(1)} MB</span>`;
                tooltip.style.display = 'block';
                const ttWidth = tooltip.offsetWidth;
                const chartWidth = u.bbox.width;
                let ttLeft = left - ttWidth / 2;
                if (ttLeft < 0) ttLeft = 0;
                if (ttLeft + ttWidth > chartWidth) ttLeft = chartWidth - ttWidth;
                tooltip.style.left = ttLeft + 'px';
                tooltip.style.top = (top - tooltip.offsetHeight - 10) + 'px';
            }
        }
    });

    const opts = {
        width: container.clientWidth || 300,
        height: options.height || 200,
        cursor: { drag: { x: true, y: false, setScale: true }, bind: { dblclick: () => null } },
        legend: { show: false },
        scales: {
            x: { time: true },
            y: { range: (u, min, max) => [0, max * 1.1] }
        },
        axes: [
            { stroke: '#888', grid: { stroke: '#8881' }, ticks: { show: false }, gap: 2, size: timeAxisSize,
              values: timeAxisValues
            },
            {
                stroke: '#888',
                grid: { stroke: '#8881' },
                // Wide enough for the decimals of a day with little WAL.
                size: (u, vals) => Math.max(30, 8 * Math.max(0, ...(vals || []).map(v => String(v).length)) + 10),
                ticks: { show: false },
                gap: 2,
                values: (u, vals) => vals.map(fmtAxisMB)
            }
        ],
        series: [
            {},
            // Distance: invisible series (drawn as bars in hook)
            { fill: 'transparent', stroke: 'transparent', width: 0, points: { show: false }, paths: () => null },
            // Estimate: dashed line
            { stroke: estColor, width: 2, dash: [6, 4], points: { show: false } }
        ],
        plugins: [tooltipPlugin()],
        hooks: {
            draw: [u => {
                const ctx = u.ctx;
                const xd = u.data[0];
                const dist = u.data[1];
                // Keep the bars in the plot: the first one, centred on its
                // edge, used to cover the Y axis labels ("100" read "10").
                ctx.save();
                ctx.beginPath();
                ctx.rect(u.bbox.left, u.bbox.top, u.bbox.width, u.bbox.height);
                ctx.clip();
                const barW = Math.max(4, (u.bbox.width / xd.length) * 0.6);
                const radius = Math.min(3, barW / 3);
                const y0 = u.valToPos(0, 'y', true);
                const yMax = u.valToPos(u.scales.y.max, 'y', true);

                // Draw pink background bands for "too frequent" warning periods
                if (warningTimes.length > 0) {
                    ctx.fillStyle = 'rgba(220, 53, 69, 0.25)';
                    // Group warnings within 60s into clusters
                    let clusterStart = warningTimes[0];
                    let clusterEnd = warningTimes[0];
                    for (let i = 1; i <= warningTimes.length; i++) {
                        if (i < warningTimes.length && warningTimes[i] - clusterEnd < 120) {
                            clusterEnd = warningTimes[i];
                        } else {
                            // Draw this cluster with some padding
                            const pad = Math.max(30, (clusterEnd - clusterStart) * 0.1);
                            const x1 = u.valToPos(clusterStart - pad, 'x', true);
                            const x2 = u.valToPos(clusterEnd + pad, 'x', true);
                            ctx.fillRect(x1, yMax, x2 - x1, y0 - yMax);
                            if (i < warningTimes.length) {
                                clusterStart = warningTimes[i];
                                clusterEnd = warningTimes[i];
                            }
                        }
                    }
                }

                ctx.fillStyle = barColor;
                for (let i = 0; i < xd.length; i++) {
                    const v = dist[i] || 0;
                    if (v <= 0) continue;
                    const x = u.valToPos(xd[i], 'x', true);
                    const yTop = u.valToPos(v, 'y', true);
                    const h = y0 - yTop;

                    ctx.beginPath();
                    ctx.moveTo(x - barW/2, y0);
                    ctx.lineTo(x - barW/2, yTop + radius);
                    ctx.quadraticCurveTo(x - barW/2, yTop, x - barW/2 + radius, yTop);
                    ctx.lineTo(x + barW/2 - radius, yTop);
                    ctx.quadraticCurveTo(x + barW/2, yTop, x + barW/2, yTop + radius);
                    ctx.lineTo(x + barW/2, y0);
                    ctx.closePath();
                    ctx.fill();
                }
                ctx.restore();
            }]
        }
    };

    const chart = new uPlot(opts, [xData, distData, estData], container);
    charts.set(containerId, chart);
    bindDblclickReset(chart, () => resetChartZoom(containerId));

    const [minT, maxT] = periodSpan(xData[0], xData[xData.length - 1]);
    chart._originalXRange = [minT, maxT];
    if (window.QL_PERIOD) chart.setScale('x', { min: minT, max: maxT });

    const resizeObserver = new ResizeObserver(() => {
        if (container.clientWidth > 0) {
            chart.setSize({ width: container.clientWidth, height: opts.height });
        }
    });
    resizeObserver.observe(container);
    chart._ro = resizeObserver;

    return chart;
}

// Destroy and deregister any chart already mounted at containerId, then clear
// its container markup. Shared by all inline Cluster-A builders (time,
// duration, concurrent sessions) ahead of a rebuild — interval change, filter
// reset, or full reload all recreate the chart in place.
function clearPreviousChart(containerId, container) {
    if (charts.has(containerId)) {
        const prev = charts.get(containerId);
        prev._ro?.disconnect();
        prev.destroy();
        charts.delete(containerId);
    }
    container.innerHTML = '';
}

// Shared factory for the three single-series bar-chart builders (time,
// duration, concurrent sessions) and their modal "Large" twins (Cluster A).
// Callers — the thin per-chart wrappers below — resolve everything that
// legitimately differs per builder or per variant: parsed/sorted source
// data, colors, axis descriptors, the tooltip plugin instance, and
// select/onSelect wiring. This factory owns only what is byte-identical
// across all six call sites: the uPlot option skeleton (cursor, legend,
// the `[0, null]` y-scale anchor, the invisible anchor series), the
// rounded-bar canvas draw hook (also handles the concurrent chart's stacked
// grey/colored bars — when `yPre` is absent every bucket's "pre" share is 0,
// which collapses the stacked draw to the plain single-color bar, so one
// hook serves both shapes), the setScale re-bin block (with the
// `_resampling` reentrancy guard), instance prop stamping, and — inline
// only — chart registry bookkeeping + ResizeObserver.
function makeBarChart({
    variant,             // 'inline' | 'large'
    container,           // resolved DOM element to mount into
    containerId,         // string id (inline only: registry key + reset target)
    width, height,
    axes,                // fully-built 2-element uPlot axes array
    baseColor,           // resolved bar fill color, captured once like the originals
    getMedianColor,      // () => string, invoked at draw time (mirrors each site's original expression)
    radiusCap,           // rounded-bar corner-radius cap: 3 inline, 4 large
    xData, yData,        // initial binned series
    yPre,                // initial pre-log stacked series (concurrent only; else undefined)
    tooltipPlugin: chartTooltipPlugin, // ready-made plugin instance
    enableSelect,        // include `select: { show: true }` in opts
    enableOnSelect,      // install the setSelect hook (createTimeChart inline only)
    onSelect,            // callback forwarded by that hook, or null
    rebinProp,           // '_times' | '_executions' | '_events'
    rebinValue,          // array stashed on chart[rebinProp] and fed back into rebinFn on zoom
    rebinFn,             // binTimestamps | binDurations | binConcurrentSessions
    minT, maxT, interval, median,
}) {
    const opts = {
        width, height,
        cursor: { drag: { x: true, y: false, setScale: true }, bind: { dblclick: () => null } },
        legend: { show: false },
        scales: {
            x: { time: true },
            y: { range: [0, null] }
        },
        axes,
        series: [
            {},
            {
                fill: 'transparent',
                stroke: 'transparent',
                width: 0,
                points: { show: false },
                paths: () => null
            }
        ],
        plugins: [chartTooltipPlugin],
        hooks: {
            draw: [u => {
                const ctx = u.ctx;
                ctx.save();
                const xd = u.data[0];
                const yd = u.data[1];
                const barWidth = Math.max(2, (u.bbox.width / xd.length) * 0.75);
                const radius = Math.min(radiusCap, barWidth / 3);

                // Draw median line first (behind bars)
                const currentMedian = u._median || 0;
                if (currentMedian > 0) {
                    const yMed = u.valToPos(currentMedian, 'y', true);
                    const { left, width } = u.bbox;
                    ctx.strokeStyle = getMedianColor();
                    ctx.lineWidth = 1;
                    ctx.setLineDash([4, 4]);
                    ctx.beginPath();
                    ctx.moveTo(left, yMed);
                    ctx.lineTo(left + width, yMed);
                    ctx.stroke();
                    ctx.setLineDash([]);
                }

                // Draw bars (stacked: grey pre-log, colored new — pre-log share is
                // 0 for time/duration charts since they never set `_yPre`, which
                // collapses this to the plain single-color rounded bar)
                const preData = u._yPre;
                const preColor = getComputedStyle(document.documentElement).getPropertyValue('--text-muted')?.trim() || '#999';
                for (let i = 0; i < xd.length; i++) {
                    const x = u.valToPos(xd[i], 'x', true);
                    const y0 = u.valToPos(0, 'y', true);
                    const total = yd[i];
                    const pre = preData ? preData[i] : 0;
                    const newVal = total - pre;

                    if (pre > 0) {
                        const yPreY = u.valToPos(pre, 'y', true);
                        ctx.fillStyle = preColor;
                        ctx.beginPath();
                        if (newVal > 0) {
                            ctx.rect(x - barWidth/2, yPreY, barWidth, y0 - yPreY);
                        } else {
                            ctx.moveTo(x - barWidth/2, y0);
                            ctx.lineTo(x - barWidth/2, yPreY + radius);
                            ctx.quadraticCurveTo(x - barWidth/2, yPreY, x - barWidth/2 + radius, yPreY);
                            ctx.lineTo(x + barWidth/2 - radius, yPreY);
                            ctx.quadraticCurveTo(x + barWidth/2, yPreY, x + barWidth/2, yPreY + radius);
                            ctx.lineTo(x + barWidth/2, y0);
                            ctx.closePath();
                        }
                        ctx.fill();
                    }

                    if (newVal > 0) {
                        const yTop = u.valToPos(total, 'y', true);
                        const yBottom = pre > 0 ? u.valToPos(pre, 'y', true) : y0;
                        ctx.fillStyle = baseColor;
                        ctx.beginPath();
                        ctx.moveTo(x - barWidth/2, yBottom);
                        ctx.lineTo(x - barWidth/2, yTop + radius);
                        ctx.quadraticCurveTo(x - barWidth/2, yTop, x - barWidth/2 + radius, yTop);
                        ctx.lineTo(x + barWidth/2 - radius, yTop);
                        ctx.quadraticCurveTo(x + barWidth/2, yTop, x + barWidth/2, yTop + radius);
                        ctx.lineTo(x + barWidth/2, yBottom);
                        ctx.closePath();
                        ctx.fill();
                    }
                }
                ctx.restore();
            }],
            setScale: [u => {
                // Re-sample on zoom
                if (!u[rebinProp] || u._resampling) return;
                const xScale = u.scales.x;
                const newMin = xScale.min;
                const newMax = xScale.max;
                if (newMin == null || newMax == null) return;

                const rangeChanged = !u._lastRange || Math.abs(u._lastRange[0] - newMin) > 1 || Math.abs(u._lastRange[1] - newMax) > 1;

                if (rangeChanged) {
                    u._lastRange = [newMin, newMax];
                    // Re-bin for the visible range
                    const { xData: newX, yData: newY, yPre: newYPre, median: newMedian } = rebinFn(u[rebinProp], newMin, newMax, u._interval);
                    u._median = newMedian;
                    u._yPre = newYPre;
                    u._resampling = true;
                    u.setData([newX, newY], false);
                    u._resampling = false;
                    // Force batch/commit cycle to reset cursor state
                    u.batch(() => {
                        u.setScale('x', { min: newMin, max: newMax });
                    });
                }
            }]
        }
    };
    if (enableSelect) opts.select = { show: true };
    if (enableOnSelect) {
        opts.hooks.setSelect = [u => {
            if (onSelect && u.select.width > 10) {
                const minX = u.posToVal(u.select.left, 'x');
                const maxX = u.posToVal(u.select.left + u.select.width, 'x');
                onSelect(new Date(minX * 1000), new Date(maxX * 1000));
            }
        }];
    }

    const chart = new uPlot(opts, [xData, yData], container);

    if (variant === 'inline') {
        charts.set(containerId, chart);
        bindDblclickReset(chart, () => resetChartZoom(containerId));
    }

    // Store data for re-sampling
    chart[rebinProp] = rebinValue;
    chart._interval = interval;
    chart._originalXRange = [minT, maxT];
    chart._lastRange = null;
    chart.setScale('x', { min: minT, max: maxT });
    chart._median = median;
    if (yPre !== undefined) chart._yPre = yPre;

    if (variant === 'inline') {
        // Handle resize
        const resizeObserver = new ResizeObserver(() => {
            if (container.clientWidth > 0) {
                chart.setSize({ width: container.clientWidth, height });
            }
        });
        resizeObserver.observe(container);
        chart._ro = resizeObserver;
    }

    return chart;
}

// periodSpan widens a chart's time span to the period on screen when a split
// report sets one (window.QL_PERIOD, [start, end] in the charts' seconds): a
// day reads from 00:00 to 24:00, the day still running too.
function periodSpan(minT, maxT) {
    const p = window.QL_PERIOD;
    return p ? [Math.min(minT, p[0]), Math.max(maxT, p[1])] : [minT, maxT];
}

// Create interactive time chart with uPlot
export function createTimeChart(containerId, timestamps, options = {}) {
    const container = document.getElementById(containerId);
    if (!container || !timestamps || timestamps.length === 0) return null;

    clearPreviousChart(containerId, container);

    // Parse timestamps
    const times = timestamps.map(t => new Date(t).getTime() / 1000).filter(t => !isNaN(t)).sort((a, b) => a - b);
    if (times.length === 0) return null;

    const [minT, maxT] = periodSpan(times[0], times[times.length - 1]);
    const interval = options.interval !== undefined ? options.interval : (chartIntervalMap.get(containerId) ?? defaultInterval);

    // Initial binning
    const { xData, yData, median } = binTimestamps(times, minT, maxT, interval);

    // Colors for gradient (light to dark based on intensity)
    const baseColor = options.color || getComputedStyle(document.documentElement).getPropertyValue('--chart-bar').trim() || '#5a9bd5';

    // Range selection callback for filtering
    const onSelect = options.onSelect || null;

    return makeBarChart({
        variant: 'inline',
        container, containerId,
        width: container.clientWidth || 300,
        height: options.height || 120,
        axes: [
            {
                stroke: getComputedStyle(document.documentElement).getPropertyValue('--text').trim(),
                grid: { show: false },
                ticks: { show: false },
                values: options.utc ? timeAxisValuesUTC : timeAxisValues,
                size: timeAxisSize,
                font: '10px system-ui'
            },
            {
                stroke: getComputedStyle(document.documentElement).getPropertyValue('--text').trim(),
                grid: { show: false },
                ticks: { show: false },
                size: 30,
                font: '10px system-ui'
            }
        ],
        baseColor,
        getMedianColor: () => getComputedStyle(document.documentElement).getPropertyValue('--text-muted').trim(),
        radiusCap: 3,
        xData, yData,
        tooltipPlugin: tooltipPlugin({ utc: options.utc }),
        enableSelect: true,
        enableOnSelect: true,
        onSelect,
        rebinProp: '_times',
        rebinValue: times,
        rebinFn: binTimestamps,
        minT, maxT, interval, median,
    });
}

// Create duration distribution chart (sum of query durations per time bucket)
export function createDurationChart(containerId, executions, options = {}) {
    const container = document.getElementById(containerId);
    if (!container || !executions || executions.length === 0) return null;

    clearPreviousChart(containerId, container);

    // Sort by timestamp
    const sorted = [...executions].sort((a, b) => a.t - b.t);
    if (sorted.length === 0) return null;

    const [minT, maxT] = periodSpan(sorted[0].t, sorted[sorted.length - 1].t);
    const interval = options.interval !== undefined ? options.interval : (chartIntervalMap.get(containerId) ?? defaultInterval);

    // Initial binning (sums durations in seconds)
    const { xData, yData, median } = binDurations(sorted, minT, maxT, interval);

    const baseColor = options.color || getComputedStyle(document.documentElement).getPropertyValue('--chart-bar').trim() || '#5a9bd5';

    // Tooltip plugin for duration (shows seconds)
    function durationTooltipPlugin() {
        let tooltip = null;
        return {
            hooks: {
                init: u => {
                    tooltip = document.createElement('div');
                    tooltip.className = 'chart-tooltip';
                    tooltip.style.display = 'none';
                    u.over.appendChild(tooltip);
                },
                setCursor: u => {
                    if (u._resampling) { tooltip.style.display = 'none'; return; }
                    const { idx } = u.cursor;
                    const data0 = u.data[0];
                    const data1 = u.data[1];
                    if (idx == null || !data0 || idx < 0 || idx >= data0.length) {
                        tooltip.style.display = 'none';
                        return;
                    }
                    const x = data0[idx];
                    const y = data1[idx];
                    if (x === undefined || y === undefined || !Number.isFinite(x)) {
                        tooltip.style.display = 'none';
                        return;
                    }
                    const d = new Date(x * 1000);
                    const timeStr = d.toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', hour12: false });
                    // Format duration nicely
                    const durStr = y >= 60 ? `${(y/60).toFixed(1)}m` : `${y.toFixed(1)}s`;
                    tooltip.innerHTML = `${timeStr} · ${durStr}`;
                    const left = u.valToPos(x, 'x');
                    const top = u.valToPos(y, 'y');
                    tooltip.style.display = 'block';
                    tooltip.style.left = Math.min(left, u.over.clientWidth - 100) + 'px';
                    tooltip.style.top = Math.max(0, top - 40) + 'px';
                }
            }
        };
    }

    return makeBarChart({
        variant: 'inline',
        container, containerId,
        width: container.clientWidth || 300,
        height: options.height || 120,
        axes: [
            {
                stroke: getComputedStyle(document.documentElement).getPropertyValue('--text').trim(),
                grid: { show: false },
                ticks: { show: false },
                values: timeAxisValues,
                size: timeAxisSize,
                font: '10px system-ui'
            },
            {
                stroke: getComputedStyle(document.documentElement).getPropertyValue('--text').trim(),
                grid: { show: false },
                ticks: { show: false },
                size: 40,
                font: '10px system-ui',
                values: (u, vals) => vals.map(v => v >= 60 ? `${(v/60).toFixed(0)}m` : `${v.toFixed(0)}s`)
            }
        ],
        baseColor,
        getMedianColor: () => getComputedStyle(document.documentElement).getPropertyValue('--text-muted').trim(),
        radiusCap: 3,
        xData, yData,
        tooltipPlugin: durationTooltipPlugin(),
        enableSelect: true,
        rebinProp: '_executions',
        rebinValue: sorted,
        rebinFn: binDurations,
        minT, maxT, interval, median,
    });
}

// Paint one rounded-top bar (flat bottom at y0, quarter-round top corners at
// yTop) in `color`. Local to makeDualAxisChart: its two visible series (count
// and the right-axis metric) are drawn side by side rather than stacked, so
// each needs exactly this shape — unlike makeBarChart's stacked pre/new
// draw, which stays untouched and separate (see module notes on Cluster B).
function drawRoundedTopBar(ctx, x, barWidth, y0, yTop, radius, color) {
    ctx.fillStyle = color;
    ctx.beginPath();
    ctx.moveTo(x - barWidth / 2, y0);
    ctx.lineTo(x - barWidth / 2, yTop + radius);
    ctx.quadraticCurveTo(x - barWidth / 2, yTop, x - barWidth / 2 + radius, yTop);
    ctx.lineTo(x + barWidth / 2 - radius, yTop);
    ctx.quadraticCurveTo(x + barWidth / 2, yTop, x + barWidth / 2, yTop + radius);
    ctx.lineTo(x + barWidth / 2, y0);
    ctx.closePath();
    ctx.fill();
}

// Shared factory for the two dual-axis "combined" bar-chart builders (SQL:
// count+duration, temp files: count+size) and their modal "Large" twins
// (Cluster B). Callers resolve everything that legitimately differs per
// builder or per variant: parsed/sorted source data, colors, the fully-built
// 3-axis descriptor array, the tooltip plugin instance, and the re-bin
// adapter over binCombinedData/binTempFilesData. This factory owns only what
// is byte-identical (modulo those parameters) across all four call sites:
// the uPlot option skeleton (cursor, select, legend, the two dual-axis
// `[0, null]` scales, the two invisible anchor series), the side-by-side
// rounded-bar draw hook (count on the left half, the right-axis metric on
// the right half, collapsing to a full-width bar when the other series is
// hidden via the legend toggle), the setScale re-bin block, instance prop
// stamping (including `_seriesVisible`, keyed generically by `y2Scale` so
// `toggleCombinedSeries` and the legend markup — 'duration' for SQL, 'size'
// for temp files — keep working unmodified), and — inline only — chart
// registry bookkeeping + ResizeObserver.
//
// One real behavioral asymmetry predates this refactor and is preserved via
// `rebinDebounce`: the SQL combined charts guard re-binning with a
// `_lastRange` delta check (only re-bin if the visible range actually moved
// by more than a second), while the temp-files combined charts re-bin on
// every setScale where the visible span exceeds a second, with no such
// debounce. This is carried over verbatim, not "fixed", per the
// render/behavior-neutral mandate.
function makeDualAxisChart({
    variant,             // 'inline' | 'large'
    container,           // resolved DOM element to mount into
    containerId,         // string id (inline only: registry key + reset target)
    width, height,
    axes,                // fully-built 3-element uPlot axes array (x, y-left, y2-right)
    y2Scale,             // 'duration' | 'size' — scale name, _seriesVisible key, and series[2].scale
    y2Label,             // 'Duration' | 'Size' — series[2].label
    countColor, y2Color, mutedColor, // resolved colors used by the draw hook
    radiusCap,           // rounded-bar corner-radius cap: 2 inline, 3 large
    minBarWidth,         // Math.max floor for totalBarWidth: 4 (SQL both, temp files inline), 6 (temp files large)
    xData, countData, y2Data, medianCount, // initial binned series
    tooltipPlugin: chartTooltipPlugin, // ready-made plugin instance
    sourceProp,          // '_rawData' | '_events' — instance prop the re-bin hook reads from
    sourceValue,         // stashed on chart[sourceProp]
    rebinFn,             // (source, newMin, newMax, interval) => { xData, countData, y2Data, medianCount }
    rebinDebounce,       // true: SQL-style `_lastRange` guard; false: temp-files-style width>1 only
    minT, maxT, interval,
}) {
    const opts = {
        width, height,
        cursor: { drag: { x: true, y: false, setScale: true }, bind: { dblclick: () => null } },
        select: { show: true },
        legend: { show: false },
        scales: {
            x: { time: true },
            y: { range: [0, null] },
            [y2Scale]: { range: [0, null] }
        },
        axes,
        series: [
            {},
            { label: 'Count', scale: 'y', stroke: 'transparent', fill: 'transparent', points: { show: false }, paths: () => null },
            { label: y2Label, scale: y2Scale, stroke: 'transparent', fill: 'transparent', points: { show: false }, paths: () => null }
        ],
        plugins: [chartTooltipPlugin],
        hooks: {
            draw: [u => {
                const ctx = u.ctx;
                ctx.save();
                const xd = u.data[0];
                const countY = u.data[1];
                const y2Y = u.data[2];
                const bothVisible = u._seriesVisible.count && u._seriesVisible[y2Scale];
                const totalBarWidth = Math.max(minBarWidth, (u.bbox.width / xd.length) * 0.7);
                const barWidth = bothVisible ? totalBarWidth / 2 - 1 : totalBarWidth;
                const radius = Math.min(radiusCap, barWidth / 4);

                // Draw median line first (behind bars)
                if (u._seriesVisible.count) {
                    const currentMedian = u._medianCount || 0;
                    if (currentMedian > 0) {
                        const yMed = u.valToPos(currentMedian, 'y', true);
                        const { left, width } = u.bbox;
                        ctx.strokeStyle = mutedColor;
                        ctx.lineWidth = 1;
                        ctx.setLineDash([4, 4]);
                        ctx.beginPath();
                        ctx.moveTo(left, yMed);
                        ctx.lineTo(left + width, yMed);
                        ctx.stroke();
                        ctx.setLineDash([]);
                    }
                }

                for (let i = 0; i < xd.length; i++) {
                    const xCenter = u.valToPos(xd[i], 'x', true);
                    const y0Count = u.valToPos(0, 'y', true);
                    const y0Y2 = u.valToPos(0, y2Scale, true);

                    // Draw count bar (left side if both visible)
                    if (u._seriesVisible.count && countY[i] > 0) {
                        const x = bothVisible ? xCenter - barWidth / 2 - 0.5 : xCenter;
                        const y = u.valToPos(countY[i], 'y', true);
                        const h = y0Count - y;
                        if (h > 0) drawRoundedTopBar(ctx, x, barWidth, y0Count, y, radius, countColor);
                    }

                    // Draw y2 bar (right side if both visible)
                    if (u._seriesVisible[y2Scale] && y2Y[i] > 0) {
                        const x = bothVisible ? xCenter + barWidth / 2 + 0.5 : xCenter;
                        const y = u.valToPos(y2Y[i], y2Scale, true);
                        const h = y0Y2 - y;
                        if (h > 0) drawRoundedTopBar(ctx, x, barWidth, y0Y2, y, radius, y2Color);
                    }
                }
                ctx.restore();
            }],
            setScale: [u => {
                if (u._resampling) return;
                const xScale = u.scales.x;
                const newMin = xScale.min;
                const newMax = xScale.max;
                if (newMin == null || newMax == null) return;

                let shouldRebin;
                if (rebinDebounce) {
                    if (!u[sourceProp]) return;
                    shouldRebin = !u._lastRange || Math.abs(u._lastRange[0] - newMin) > 1 || Math.abs(u._lastRange[1] - newMax) > 1;
                } else {
                    shouldRebin = (newMax - newMin) > 1;
                }
                if (!shouldRebin) return;

                if (rebinDebounce) u._lastRange = [newMin, newMax];
                const { xData: newX, countData: newCount, y2Data: newY2, medianCount: newMed } = rebinFn(u[sourceProp], newMin, newMax, u._interval);
                u._medianCount = newMed;
                u._resampling = true;
                u.setData([newX, newCount, newY2], false);
                u._resampling = false;
                u.batch(() => {
                    u.setScale('x', { min: newMin, max: newMax });
                });
            }]
        }
    };

    const chart = new uPlot(opts, [xData, countData, y2Data], container);

    if (variant === 'inline') {
        charts.set(containerId, chart);
        bindDblclickReset(chart, () => resetChartZoom(containerId));
    }

    // Store data for re-sampling
    chart[sourceProp] = sourceValue;
    chart._interval = interval;
    chart._originalXRange = [minT, maxT];
    chart._lastRange = null;
    chart.setScale('x', { min: minT, max: maxT });
    chart._medianCount = medianCount;
    chart._seriesVisible = { count: true, [y2Scale]: true };

    if (variant === 'inline') {
        chart._containerId = containerId;
        // Handle resize
        const resizeObserver = new ResizeObserver(() => {
            if (container.clientWidth > 0) {
                chart.setSize({ width: container.clientWidth, height });
            }
        });
        resizeObserver.observe(container);
        chart._ro = resizeObserver;
    }

    return chart;
}

// Create combined SQL chart with grouped bars (count + duration side by side)
export function createCombinedSQLChart(containerId, rawData, options = {}) {
    const container = document.getElementById(containerId);
    if (!container || !rawData) return null;

    const { times, executions } = rawData;
    if (!times || times.length === 0) return null;

    clearPreviousChart(containerId, container);

    const [minT, maxT] = periodSpan(times[0], times[times.length - 1]);
    const interval = options.interval !== undefined ? options.interval : (chartIntervalMap.get(containerId) ?? defaultInterval);

    // Initial binning
    const { xData, countData, durationData: y2Data, medianCount } = binCombinedData(times, executions, minT, maxT, interval);

    const countColor = getComputedStyle(document.documentElement).getPropertyValue('--chart-bar').trim() || '#5a9bd5';
    const durationColor = getComputedStyle(document.documentElement).getPropertyValue('--accent').trim() || '#f5a623';
    const textColor = getComputedStyle(document.documentElement).getPropertyValue('--text').trim();
    const mutedColor = getComputedStyle(document.documentElement).getPropertyValue('--text-muted').trim();

    // Custom tooltip for combined chart
    function combinedTooltipPlugin() {
        let tooltip = null;
        return {
            hooks: {
                init: u => {
                    tooltip = document.createElement('div');
                    tooltip.className = 'chart-tooltip';
                    tooltip.style.display = 'none';
                    u.over.appendChild(tooltip);
                },
                setCursor: u => {
                    if (u._resampling) { tooltip.style.display = 'none'; return; }
                    const { idx } = u.cursor;
                    const xd = u.data[0];
                    const countY = u.data[1];
                    const durY = u.data[2];
                    if (idx == null || !xd || idx < 0 || idx >= xd.length) {
                        tooltip.style.display = 'none';
                        return;
                    }
                    const x = xd[idx];
                    const count = countY[idx];
                    const dur = durY[idx];
                    if (x === undefined || !Number.isFinite(x)) {
                        tooltip.style.display = 'none';
                        return;
                    }
                    const d = new Date(x * 1000);
                    const timeStr = d.toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', hour12: false });
                    const durStr = dur >= 60 ? `${(dur/60).toFixed(1)}m` : `${dur.toFixed(1)}s`;
                    let parts = [timeStr];
                    if (u._seriesVisible.count) parts.push(`${fmt(count)} queries`);
                    if (u._seriesVisible.duration) parts.push(durStr);
                    tooltip.innerHTML = parts.join(' · ');
                    const left = u.valToPos(x, 'x');
                    const topCount = u._seriesVisible.count ? u.valToPos(count, 'y', true) : u.bbox.top + u.bbox.height;
                    const topDur = u._seriesVisible.duration ? u.valToPos(dur, 'duration', true) : u.bbox.top + u.bbox.height;
                    const top = Math.min(topCount, topDur);
                    tooltip.style.display = 'block';
                    tooltip.style.left = Math.min(left, u.over.clientWidth - 140) + 'px';
                    tooltip.style.top = Math.max(0, top - 40) + 'px';
                }
            }
        };
    }

    return makeDualAxisChart({
        variant: 'inline',
        container, containerId,
        width: container.clientWidth || 300,
        height: options.height || 150,
        axes: [
            {
                stroke: textColor,
                grid: { show: false },
                ticks: { show: false },
                values: timeAxisValues,
                size: timeAxisSize,
                font: '10px system-ui'
            },
            {
                stroke: countColor,
                grid: { show: false },
                ticks: { show: false },
                size: 35,
                font: '10px system-ui',
                side: 3  // left
            },
            {
                scale: 'duration',
                stroke: durationColor,
                grid: { show: false },
                ticks: { show: false },
                size: 40,
                font: '10px system-ui',
                side: 1,  // right
                values: (u, vals) => vals.map(v => v >= 60 ? `${(v/60).toFixed(0)}m` : `${v.toFixed(0)}s`)
            }
        ],
        y2Scale: 'duration',
        y2Label: 'Duration',
        countColor, y2Color: durationColor, mutedColor,
        radiusCap: 2, minBarWidth: 4,
        xData, countData, y2Data, medianCount,
        tooltipPlugin: combinedTooltipPlugin(),
        sourceProp: '_rawData',
        sourceValue: rawData,
        rebinFn: (source, newMin, newMax, iv) => {
            const r = binCombinedData(source.times, source.executions, newMin, newMax, iv);
            return { xData: r.xData, countData: r.countData, y2Data: r.durationData, medianCount: r.medianCount };
        },
        rebinDebounce: true,
        minT, maxT, interval,
    });
}

// Toggle series visibility for combined chart
export function toggleCombinedSeries(chartId, series) {
    const chart = charts.get(chartId);
    if (!chart || !chart._seriesVisible) return;
    chart._seriesVisible[series] = !chart._seriesVisible[series];
    // Update legend UI
    const legendItem = document.querySelector(`[data-chart="${chartId}"][data-series="${series}"]`);
    if (legendItem) {
        legendItem.classList.toggle('disabled', !chart._seriesVisible[series]);
    }
    chart.redraw();
}

// Create concurrent sessions chart using sweep-line algorithm
// Shared x-axis tick formatter for the concurrent-sessions chart (inline and
// Large). Unlike timeAxisValues/timeAxisSize (which read the *live* x-scale
// so ticks adapt while zooming), this closes over `multiDay` computed once
// from the full original range at chart-creation time — a pre-existing
// quirk carried over verbatim: this chart's tick density does not adapt on
// zoom, unlike the time/duration charts.
function concurrentAxisTickValues(multiDay) {
    return (u, vals) => vals.map((v, i) => {
        const d = new Date(v * 1000);
        const time = d.toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', hour12: false });
        if (!multiDay) return time;
        const prevDay = i > 0 ? new Date(vals[i - 1] * 1000).getDate() : -1;
        if (i === 0 || d.getDate() !== prevDay) {
            return time + '\n' + d.toLocaleDateString('en-US', { day: 'numeric', month: 'short' });
        }
        return time;
    });
}

// Tooltip for sessions - no _resampling check, rely on data validation.
// Shared verbatim between createConcurrentChart and createConcurrentChartLarge.
function sessionsTooltipPlugin() {
    let tooltip = null;
    return {
        hooks: {
            init: u => {
                tooltip = document.createElement('div');
                tooltip.className = 'chart-tooltip';
                tooltip.style.display = 'none';
                u.over.appendChild(tooltip);
            },
            setCursor: u => {
                const { idx } = u.cursor;
                if (idx == null) { tooltip.style.display = 'none'; return; }
                const data0 = u.data?.[0];
                const data1 = u.data?.[1];
                if (!data0 || !data1 || idx < 0 || idx >= data0.length) {
                    tooltip.style.display = 'none';
                    return;
                }
                const x = data0[idx];
                const y = data1[idx];
                if (!Number.isFinite(x) || !Number.isFinite(y)) {
                    tooltip.style.display = 'none';
                    return;
                }
                const left = u.valToPos(x, 'x');
                const top = u.valToPos(y, 'y');
                if (!Number.isFinite(left) || !Number.isFinite(top)) {
                    tooltip.style.display = 'none';
                    return;
                }
                const d = new Date(x * 1000);
                const timeStr = d.toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', hour12: false });
                tooltip.innerHTML = `${timeStr} · ${Math.round(y)} sessions`;
                tooltip.style.display = 'block';
                tooltip.style.left = Math.min(left, u.over.clientWidth - 100) + 'px';
                tooltip.style.top = Math.max(0, top - 40) + 'px';
            }
        }
    };
}

export function createConcurrentChart(containerId, sessions, options = {}) {
    const container = document.getElementById(containerId);
    if (!container || !sessions || sessions.length === 0) return null;

    clearPreviousChart(containerId, container);

    // Parse session events first to get time range
    const logStartT = options.logStart ? new Date(options.logStart).getTime() : null;
    const events = [];
    sessions.forEach(s => {
        const start = new Date(s.s).getTime();
        const end = new Date(s.e).getTime();
        if (!isNaN(start) && !isNaN(end)) {
            const pre = logStartT ? (start < logStartT) : false;
            events.push({ time: start, delta: 1, pre });
            events.push({ time: end, delta: -1, pre });
        }
    });
    if (events.length === 0) return null;

    // Sort events: by time, then starts before ends
    events.sort((a, b) => a.time - b.time || b.delta - a.delta);

    // Find time range
    const [minT, maxT] = periodSpan(events[0].time / 1000, events[events.length - 1].time / 1000);
    const interval = options.interval !== undefined ? options.interval : (chartIntervalMap.get(containerId) ?? defaultInterval);

    // Initial binning
    // A period wider than the log (the day still running) stays empty past it.
    const dataEnd = options.logEnd ? new Date(options.logEnd).getTime() / 1000 + 1 || Infinity : Infinity;
    const rebinSessions = (ev, a, b, i) => binConcurrentSessions(ev, a, b, i, dataEnd);
    const { xData, yData, yPre, median } = rebinSessions(events, minT, maxT, interval);

    // Resolve CSS variable to actual color for canvas
    const resolveColor = (c) => {
        if (c && c.startsWith('var(')) {
            const varName = c.slice(4, -1);
            return getComputedStyle(document.documentElement).getPropertyValue(varName).trim() || '#f47920';
        }
        return c;
    };
    const baseColor = resolveColor(options.color) || getComputedStyle(document.documentElement).getPropertyValue('--accent').trim() || '#f47920';

    const multiDay = (maxT - minT) > 86400;

    return makeBarChart({
        variant: 'inline',
        container, containerId,
        width: container.clientWidth || 300,
        height: options.height || 120,
        axes: [
            {
                stroke: getComputedStyle(document.documentElement).getPropertyValue('--text').trim(),
                grid: { show: false }, ticks: { show: false },
                values: concurrentAxisTickValues(multiDay),
                size: multiDay ? 36 : 20, font: '10px system-ui'
            },
            {
                stroke: getComputedStyle(document.documentElement).getPropertyValue('--text').trim(),
                grid: { show: false }, ticks: { show: false },
                size: 30, font: '10px system-ui'
            }
        ],
        baseColor,
        getMedianColor: () => getComputedStyle(document.documentElement).getPropertyValue('--text-muted').trim(),
        radiusCap: 3,
        xData, yData, yPre,
        tooltipPlugin: sessionsTooltipPlugin(),
        enableSelect: false,
        rebinProp: '_events',
        rebinValue: events,
        rebinFn: rebinSessions,
        minT, maxT, interval, median,
    });
}

// Create combined temp files chart (count + size)
export function createCombinedTempFilesChart(containerId, events, options = {}) {
    const container = document.getElementById(containerId);
    if (!container || !events || events.length === 0) return null;

    // Parse events: extract timestamp and size
    const parsedEvents = events.map(e => ({
        ts: new Date(e.timestamp).getTime() / 1000,
        size: parseSizeToBytes(e.size)
    })).filter(x => !isNaN(x.ts)).sort((a, b) => a.ts - b.ts);

    if (parsedEvents.length === 0) return null;

    clearPreviousChart(containerId, container);

    const [minT, maxT] = periodSpan(parsedEvents[0].ts, parsedEvents[parsedEvents.length - 1].ts);
    const interval = options.interval !== undefined ? options.interval : (chartIntervalMap.get(containerId) ?? defaultInterval);

    // Initial binning
    const { xData, countData, sizeData: y2Data, medianCount } = binTempFilesData(parsedEvents, minT, maxT, interval);

    const countColor = getComputedStyle(document.documentElement).getPropertyValue('--chart-bar').trim() || '#5a9bd5';
    const sizeColor = getComputedStyle(document.documentElement).getPropertyValue('--accent').trim() || '#f5a623';
    const textColor = getComputedStyle(document.documentElement).getPropertyValue('--text').trim();
    const mutedColor = getComputedStyle(document.documentElement).getPropertyValue('--text-muted').trim();

    // Custom tooltip
    function tempFilesTooltipPlugin() {
        let tooltip = null;
        return {
            hooks: {
                init: u => {
                    tooltip = document.createElement('div');
                    tooltip.className = 'chart-tooltip';
                    tooltip.style.display = 'none';
                    u.over.appendChild(tooltip);
                },
                setCursor: u => {
                    if (u._resampling) { tooltip.style.display = 'none'; return; }
                    const { idx } = u.cursor;
                    const xd = u.data[0];
                    const countY = u.data[1];
                    const sizeY = u.data[2];
                    if (idx == null || !xd || idx < 0 || idx >= xd.length) {
                        tooltip.style.display = 'none';
                        return;
                    }
                    const x = xd[idx];
                    const count = countY[idx];
                    const size = sizeY[idx];
                    if (x === undefined || !Number.isFinite(x)) {
                        tooltip.style.display = 'none';
                        return;
                    }
                    const d = new Date(x * 1000);
                    const timeStr = d.toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', hour12: false });
                    let parts = [timeStr];
                    if (u._seriesVisible.count) parts.push(`${Math.round(count)} files`);
                    if (u._seriesVisible.size) parts.push(fmtBytesPrecise(size));
                    tooltip.innerHTML = parts.join(' · ');
                    const left = u.valToPos(x, 'x');
                    const topCount = u._seriesVisible.count ? u.valToPos(count, 'y', true) : u.bbox.top + u.bbox.height;
                    const topSize = u._seriesVisible.size ? u.valToPos(size, 'size', true) : u.bbox.top + u.bbox.height;
                    const top = Math.min(topCount, topSize);
                    tooltip.style.display = 'block';
                    tooltip.style.left = Math.min(left, u.over.clientWidth - 140) + 'px';
                    tooltip.style.top = Math.max(0, top - 40) + 'px';
                }
            }
        };
    }

    return makeDualAxisChart({
        variant: 'inline',
        container, containerId,
        width: container.clientWidth || 300,
        height: options.height || 150,
        axes: [
            {
                stroke: textColor,
                grid: { show: false },
                ticks: { show: false },
                values: timeAxisValues,
                size: timeAxisSize,
                font: '10px system-ui'
            },
            {
                stroke: countColor,
                grid: { show: false },
                ticks: { show: false },
                size: 35,
                font: '10px system-ui',
                side: 3  // left
            },
            {
                scale: 'size',
                stroke: sizeColor,
                grid: { show: false },
                ticks: { show: false },
                size: 50,
                font: '10px system-ui',
                side: 1,  // right
                values: (u, vals) => vals.map(v => fmtBytesShort(v))
            }
        ],
        y2Scale: 'size',
        y2Label: 'Size',
        countColor, y2Color: sizeColor, mutedColor,
        radiusCap: 2, minBarWidth: 4,
        xData, countData, y2Data, medianCount,
        tooltipPlugin: tempFilesTooltipPlugin(),
        sourceProp: '_events',
        sourceValue: parsedEvents,
        rebinFn: (source, newMin, newMax, iv) => {
            const r = binTempFilesData(source, newMin, newMax, iv);
            return { xData: r.xData, countData: r.countData, y2Data: r.sizeData, medianCount: r.medianCount };
        },
        rebinDebounce: false,
        minT, maxT, interval,
    });
}

// Build chart container HTML with controls
export function buildChartContainer(id, title, options = {}) {
    const showIntervalControl = options.showBucketControl !== false;
    const currentInterval = chartIntervalMap.get(id) ?? defaultInterval;
    const tooltip = options.tooltip || '';
    const infoIcon = tooltip ? `<ql-tooltip text="${tooltip}">i</ql-tooltip>` : '';
    return `
        <div class="chart-container">
            <div class="chart-controls">
                <span class="subsection-title" style="margin: 0; font-size: 0.7rem;">${title}${infoIcon}</span>
                <div style="display: flex; gap: 0.5rem; align-items: center;">
                    <span class="zoom-hint">drag to zoom</span>
                    ${showIntervalControl ? `
                        <select onchange="updateChartInterval('${id}', this.value)">
                            <option value="0" ${currentInterval === 0 ? 'selected' : ''}>Auto</option>
                            <option value="60" ${currentInterval === 60 ? 'selected' : ''}>1 min</option>
                            <option value="300" ${currentInterval === 300 ? 'selected' : ''}>5 min</option>
                            <option value="900" ${currentInterval === 900 ? 'selected' : ''}>15 min</option>
                            <option value="3600" ${currentInterval === 3600 ? 'selected' : ''}>1h</option>
                        </select>
                    ` : ''}
                    <button onclick="resetChartZoom('${id}')">Reset</button>
                    <button class="btn-expand" onclick="openChartModal('${id}', '${title.replace(/'/g, "\\'")}')" title="Expand chart">⛶</button>
                </div>
            </div>
            <div id="${id}" style="min-height: 120px;"></div>
        </div>
    `;
}

// Update chart with new interval
export function updateChartInterval(chartId, intervalValue) {
    const interval = parseInt(intervalValue);
    chartIntervalMap.set(chartId, interval);

    // Recreate only this specific chart
    const data = chartData.get(chartId);
    if (data) {
        const accentColor = getComputedStyle(document.documentElement).getPropertyValue('--accent').trim();
        if (data?.type === 'sessions') {
            createConcurrentChart(chartId, data.data, { color: 'var(--accent)', interval, logStart: data.logStart, logEnd: data.logEnd });
        } else if (data?.type === 'duration') {
            createDurationChart(chartId, data.data, { color: accentColor, interval });
        } else if (data?.type === 'combined') {
            createCombinedSQLChart(chartId, data.data, { interval });
        } else if (data?.type === 'checkpoints') {
            createCheckpointChart(chartId, data, { interval });
        } else if (data?.type === 'combined-tempfiles') {
            createCombinedTempFilesChart(chartId, data.events, { interval });
        } else if (data?.type === 'pgb-bars') {
            createPgBouncerBarsChart(chartId, data, { interval });
        } else {
            createTimeChart(chartId, data, { color: null, interval });
        }
    }
}

// Reset chart zoom and re-sample to original range
export function resetChartZoom(chartId) {
    const chart = charts.get(chartId);
    if (chart && chart._originalXRange) {
        const [min, max] = chart._originalXRange;
        // Clear lastRange to force re-sampling
        chart._lastRange = null;
        chart.setScale('x', { min, max });
    }
}

// Store chart data for re-creation
// chartData declared at module level

// Modal state
// modalChart declared at module level
// modalChartId declared at module level
// modalInterval declared at module level  // 0 = Auto

// Open chart in modal
export function openChartModal(chartId, title) {
    const data = chartData.get(chartId);
    if (!data) return;

    modalChartId = chartId;
    modalInterval = chartIntervalMap.get(chartId) ?? defaultInterval;

    document.getElementById('modalChartTitle').textContent = title;
    document.getElementById('modalBucketSelect').value = modalInterval;
    document.getElementById('chartModal').classList.add('active');
    document.body.style.overflow = 'hidden';

    // Hide interval select for charts that have no time bucketing
    const intervalSelect = document.getElementById('modalBucketSelect');
    intervalSelect.style.display = ['wal-distance', 'pgbr-backups', 'pgbr-wal'].includes(data?.type) ? 'none' : '';

    // Create expanded chart
    setTimeout(() => renderModalChart(), 50);
}

// Render chart in modal
export function renderModalChart() {
    const container = document.getElementById('modal-chart-container');
    container.innerHTML = '';

    const data = chartData.get(modalChartId);
    if (!data) return;

    const accentColor = getComputedStyle(document.documentElement).getPropertyValue('--accent').trim();

    // Create larger chart
    if (data?.type === 'wal-distance') {
        modalChart = createWALDistanceChart('modal-chart-container', data, { height: 500 });
    } else if (data?.type === 'checkpoints') {
        modalChart = createCheckpointChartLarge(container, data, {
            interval: modalInterval,
            height: 500
        });
    } else if (data?.type === 'sessions') {
        modalChart = createConcurrentChartLarge(container, data.data, {
            color: 'var(--accent)',
            interval: modalInterval,
            height: 500,
            logStart: data.logStart,
            logEnd: data.logEnd
        });
    } else if (data?.type === 'duration') {
        modalChart = createDurationChartLarge(container, data.data, {
            color: accentColor,
            interval: modalInterval,
            height: 500
        });
    } else if (data?.type === 'combined') {
        modalChart = createCombinedSQLChartLarge(container, data.data, {
            interval: modalInterval,
            height: 500
        });
    } else if (data?.type === 'combined-tempfiles') {
        modalChart = createCombinedTempFilesChartLarge(container, data.events, {
            interval: modalInterval,
            height: 500
        });
    } else if (data?.type === 'pgb-bars') {
        modalChart = createPgBouncerBarsChart('modal-chart-container', data, { height: 500, interval: modalInterval });
    } else if (data?.type === 'pgbr-backups') {
        modalChart = createPgbrBackupChart(container, data, { height: 500 });
    } else if (data?.type === 'pgbr-wal') {
        modalChart = createPgbrWalChart(container, data, { height: 500 });
    } else {
        modalChart = createTimeChartLarge(container, data, {
            color: null,
            interval: modalInterval,
            height: 500
        });
    }

    if (modalChart) bindDblclickReset(modalChart, resetModalZoom);

    // Add modal legend based on chart type
    let legendEl = document.getElementById('modal-chart-legend');
    if (!legendEl) {
        legendEl = document.createElement('div');
        legendEl.id = 'modal-chart-legend';
        container.parentNode.appendChild(legendEl);
    }
    legendEl.style.cssText = 'display:flex;gap:16px;justify-content:center;margin-top:8px;font-size:13px;';
    const dot = (color) => `<span style="display:inline-block;width:12px;height:12px;background:${color};border-radius:2px;vertical-align:middle;margin-right:4px;"></span>`;
    const dash = (color) => `<span style="display:inline-block;width:16px;height:0;border-top:2px dashed ${color};vertical-align:middle;margin-right:4px;"></span>`;
    const legends = {
        'sessions': `<span>${dot('var(--accent)')}Sessions</span><span>${dot('var(--text-muted)')}Pre-log</span><span>${dash('var(--text-muted)')}Median</span>`,
        'checkpoints': `<span>${dot('var(--chart-bar)')}Timed</span><span>${dot('var(--accent)')}WAL</span><span>${dot('#909399')}Other</span>`,
        'wal-distance': `<span>${dot('var(--chart-bar)')}Distance</span><span>${dash('var(--accent)')}Estimate</span>`,
        'combined': `<span>${dot('var(--chart-bar)')}Count</span><span>${dot('var(--accent)')}Duration</span><span>${dash('var(--text-muted)')}Median</span>`,
        'combined-tempfiles': `<span>${dot('var(--chart-bar)')}Count</span><span>${dot('var(--accent)')}Size</span><span>${dash('var(--text-muted)')}Median</span>`,
    };
    const defaultLegend = `<span>${dot('var(--chart-bar)')}Connections</span><span>${dash('var(--text-muted)')}Median</span>`;
    legendEl.innerHTML = data?.legend || legends[data?.type] || defaultLegend;
}

// resolvePgbColor turns a "var(--x)" token into a concrete color, since
// the canvas cannot resolve CSS custom properties in stroke/fill.
function resolvePgbColor(c) {
    const m = /^var\((--[\w-]+)\)$/.exec(c || '');
    if (!m) return c;
    return getComputedStyle(document.documentElement).getPropertyValue(m[1]).trim() || '#888';
}

// pgbValueFmt formats a y value for the pgBouncer series charts by unit.
export function pgbValueFmt(kind) {
    // Mirrors output.FormatBytes: two decimals above the byte, and the
    // same unit spelling. A rate read on a tile, in a tooltip and in the
    // text report has to be the same string, and one decimal collapsed
    // 1837 and 1814 B/s onto the same "1.8 kB/s".
    // Rounded to the byte before the unit is picked, as FormatBytes does
    // on int64(v+0.5): choosing it on the float puts 1023.5 in bytes where
    // the text report already reads 1.00 KB/s.
    if (kind === 'bytes') return (v) => (v == null ? '' : fmtBytesFull(Math.round(v)) + '/s');
    if (kind === 'micros') return (v) => {
        if (v == null) return '';
        if (v < 1000) return Math.round(v) + ' µs';
        if (v < 1e6) return (v / 1000).toFixed(1) + ' ms';
        return (v / 1e6).toFixed(2) + ' s';
    };
    if (kind === 'rate') return (v) => (v == null ? '' : v.toFixed(1) + '/s');
    return (v) => (v == null ? '' : String(v));
}

// pgbAxisFmt formats a y-axis tick. It shares pgbValueFmt's units so a
// chart reads in the same scale as its tooltip, but keeps one decimal:
// an axis carries round numbers, a measurement carries the text report's
// precision, and the two are not the same job.
export function pgbAxisFmt(kind) {
    if (kind === 'bytes') return (v) => {
        if (v == null) return '';
        const u = ['B', 'KB', 'MB', 'GB', 'TB']; let i = 0;
        while (v >= 1024 && i < u.length - 1) { v /= 1024; i++; }
        return (i === 0 ? Math.round(v) : v.toFixed(1).replace(/\.0$/, '')) + ' ' + u[i] + '/s';
    };
    if (kind === 'rate') return (v) => {
        if (v == null) return '';
        // A tick between two integers keeps its decimal: 2.5/s, not 3/s.
        return v >= 1000 ? (v / 1000).toFixed(v >= 10000 ? 0 : 1) + 'k/s' : (Number.isInteger(v) ? v : +v.toFixed(1)) + '/s';
    };
    return pgbValueFmt(kind);
}

// pgbXSpace is the minimum distance between two time ticks of a pooler
// chart, in pixels. When 80 px apart the ticks would still fall under a
// minute, they carry seconds, and an "HH:MM:SS" label is about 50 px wide;
// otherwise they fall on minutes, and the default 50 px keeps a tick per
// minute where 80 would jump to one every five, uPlot having no two-minute
// step. PGB_X_GAP is the distance between the plot and those labels.
const pgbXSpace = (u, axis, min, max, dim) => ((max - min) * 80 / dim < 60 ? 80 : 50);
const PGB_X_GAP = 8;

// chartLegend renders the external legend drawn under a chart (uPlot's own
// is hidden). `items` are [label, colour] pairs, with a third element true
// for a dashed line (a median) instead of a swatch.
export function chartLegend(items) {
    const mark = (c, dashed) => dashed
        ? `<span style="display:inline-block;width:16px;height:0;border-top:2px dashed ${c};vertical-align:middle;margin-right:4px;"></span>`
        : `<span style="display:inline-block;width:12px;height:12px;background:${c};border-radius:2px;vertical-align:middle;margin-right:4px;"></span>`;
    return `<div class="chart-legend" style="display:flex;gap:16px;justify-content:center;margin-top:4px;font-size:12px;">`
        + items.map(([label, c, dashed]) => `<span>${mark(c, dashed)}${label}</span>`).join('')
        + `</div>`;
}

// pgbAxisWidth sizes a y axis to its longest tick label, which uPlot hands
// over once formatted: "176.6 KB/s" does not fit the fixed width the
// count axes use, and a clipped label reads as another number.
function pgbAxisWidth(u, values) {
    const longest = Math.max(0, ...(values || []).map(v => String(v).length));
    return Math.max(40, Math.ceil(longest * 6.5) + 14);
}

// ---- pgBouncer bar charts -------------------------------------------
//
// A "stats:" line is an average over the stats_period that ends at its
// timestamp, so each snapshot is drawn as a bar spanning that period, not
// as a point: a line between two snapshots would invent the values in
// between. Two series sit side by side, as on the combined SQL and temp
// file charts, the second on its own right-hand axis when its scale
// differs (throughput, timing); the network chart mirrors out below in.
// The pooler's own events (restarts, pauses, reloads, console commands)
// are drawn over the bars, so a queue that a PAUSE explains is read as
// one.

// pgbPeriod is the stats_period as the series lets it be inferred: the
// median gap between snapshots, as analysis.PgBouncerMetrics.StatsPeriod
// computes it.
export function pgbPeriod(ts) {
    const gaps = [];
    for (let i = 1; i < ts.length; i++) if (ts[i] > ts[i - 1]) gaps.push(ts[i] - ts[i - 1]);
    if (!gaps.length) return 0;
    gaps.sort((a, b) => a - b);
    return gaps[Math.floor(gaps.length / 2)];
}

// pgbMarkers turns the pooler's events into chart markers: a PAUSE or a
// SUSPEND until the next RESUME, and a shutdown until the next start, are
// spans; anything else (a reload, a console command) is a line named by
// its kind. A start that ends no shutdown (the first one) is not drawn.
export function pgbMarkers(events) {
    const ev = (events || []).map(e => ({ ...e, t: new Date(e.timestamp).getTime() / 1000 })).filter(e => Number.isFinite(e.t));
    const out = [], used = new Set();
    ev.forEach((e, i) => {
        if (used.has(i)) return;
        const end = { pause: 'resume', suspend: 'resume', shutdown: 'start' }[e.kind];
        if (end) {
            const j = ev.findIndex((f, k) => k > i && f.kind === end);
            if (j >= 0) used.add(j);
            out.push({
                a: e.t, b: j >= 0 ? ev[j].t : Infinity,
                kind: e.kind === 'shutdown' ? 'restart' : 'paused',
                label: e.kind === 'shutdown' ? (j >= 0 ? 'restart' : 'shutdown') : 'paused',
                tone: e.kind === 'shutdown' ? '--danger' : '--warning',
                detail: [e.detail, j >= 0 ? ev[j].detail : ''].filter(Boolean).join(' → '),
            });
        } else if (e.kind !== 'start' && e.kind !== 'resume') {
            out.push({ a: e.t, b: e.t, kind: 'command', label: e.kind, tone: '--text-muted',
                detail: (e.detail || '').toLowerCase() === e.kind ? '' : e.detail || '' });
        }
    });
    return out;
}

// pgbBucketize groups the snapshots into buckets of `size` seconds, each
// in the bucket it was logged in, 0 keeping one bar per snapshot over
// the period it averages, [a, t] (the payload's period_start), or
// [t - period, t]. Rates are a plain mean of the snapshots; times are the
// worst snapshot, with their mean weighted by operation count as the report's
// averages are, a zero being "nothing timed" only when nothing ran
// (analysis.accumulateWeighted).
export function pgbBucketize(points, period, size) {
    const start = p => p.a ?? p.t - period;
    if (!size) return points.map(p => ({ ...p, a: start(p), b: p.t, n: 1 }));
    const out = new Map();
    const rates = ['xacts_per_sec', 'queries_per_sec', 'in_bytes_per_sec', 'out_bytes_per_sec'];
    for (const p of points) {
        // Buckets fall on the viewer's clock, the one the axis shows: a
        // day runs from its midnight.
        const off = -new Date(p.t * 1000).getTimezoneOffset() * 60;
        const k = Math.floor((p.t - 1 + off) / size) * size - off;
        if (!out.has(k)) out.set(k, { a: k, b: k + size, n: 0, xact_us: 0, wx: 0, query_us: 0, wq: 0, wait_us: 0, ww: 0, xact_max: 0, query_max: 0, wait_max: 0, ...Object.fromEntries(rates.map(r => [r, 0])) });
        const g = out.get(k);
        g.n++;
        g.xact_max = Math.max(g.xact_max, p.xact_us || 0);
        g.query_max = Math.max(g.query_max, p.query_us || 0);
        g.wait_max = Math.max(g.wait_max, p.wait_us || 0);
        for (const r of rates) g[r] += p[r] || 0;
        const wX = Math.max(1, p.xacts_per_sec || 0), wQ = Math.max(1, p.queries_per_sec || 0);
        if (p.xact_us > 0 || p.xacts_per_sec > 0) { g.xact_us += (p.xact_us || 0) * wX; g.wx += wX; }
        if (p.wait_us > 0 || p.xacts_per_sec > 0) { g.wait_us += (p.wait_us || 0) * wX; g.ww += wX; }
        if (p.query_us > 0 || p.queries_per_sec > 0) { g.query_us += (p.query_us || 0) * wQ; g.wq += wQ; }
    }
    // A bar that groups snapshots shows the worst of them for the times,
    // as the text report's activity table does: a mean would flatten the
    // one snapshot a queue or a pause put at 20 s. The mean stays in the
    // tooltip.
    return [...out.values()].sort((x, y) => x.a - y.a).map(g => ({
        ...g, ...Object.fromEntries(rates.map(r => [r, g[r] / g.n])),
        xact_us: g.xact_max, query_us: g.query_max, wait_us: g.wait_max,
        xact_us_avg: g.wx ? g.xact_us / g.wx : 0, wait_us_avg: g.ww ? g.wait_us / g.ww : 0, query_us_avg: g.wq ? g.query_us / g.wq : 0,
    }));
}

// pgbBucketSize resolves the bucket control: Auto keeps one bar per
// snapshot up to 60 of them, else the smallest round bucket that brings
// them to 60 or fewer; a bucket no wider than the period is per snapshot.
const PGB_MAX_BARS = 60;
export function pgbBucketSize(points, period, interval) {
    if (interval) return interval <= period ? 0 : interval;
    if (points.length <= PGB_MAX_BARS) return 0;
    const span = points[points.length - 1].t - points[0].t + period;
    return [10, 30, 60, 300, 900, 3600, 21600, 86400].find(s => s > period && span / s <= PGB_MAX_BARS)
        || Math.ceil(span / PGB_MAX_BARS / 86400) * 86400;
}

// Log scale for the timing chart, when a series spans more than two
// orders of magnitude (its max over the median of its non-zero
// snapshots): plotted as log10(1 + µs) on a linear scale, as the
// pgBackRest backup chart does, so a zero stays on the baseline.
const PGB_DECADES = { 0: '0', 2: '100 µs', 3: '1 ms', 4: '10 ms', 5: '100 ms', 6: '1 s', 7: '10 s', 8: '100 s', 9: '1000 s' };
function pgbNeedsLog(points, keys) {
    return keys.some(k => {
        const v = points.map(p => p[k]).filter(n => n > 0).sort((a, b) => a - b);
        return v.length > 1 && v[v.length - 1] / v[Math.floor(v.length / 2)] > 100;
    });
}
function pgbLogAxis(max) {
    return {
        // At most five labelled decades, one in two from the top beyond.
        splits: () => {
            const d = Object.keys(PGB_DECADES).map(Number).filter(n => n > 0 && n <= max * 1.05);
            return [0, ...(d.length > 5 ? d.filter((n, i) => (d.length - 1 - i) % 2 === 0) : d)];
        },
        values: (u, vals) => vals.map(v => PGB_DECADES[v] ?? ''),
    };
}

// pgbDrawMarkers paints the events: in phase 'under' the shaded spans and
// their lines, before the bars; in phase 'over' the labels, after them so
// no bar hides one. A label starts at its own line and moves a row down
// when the next line or another label leaves no room.
function pgbDrawMarkers(u, phase) {
    const marks = u._pgbMarks || [];
    if (!marks.length) return;
    const r = devicePixelRatio, ctx = u.ctx, top = u.bbox.top, h = u.bbox.height;
    const lo = u.scales.x.min, hi = u.scales.x.max;
    const shown = marks.filter(m => m.b >= lo && m.a <= hi);
    const color = m => resolvePgbColor(`var(${m.tone})`);
    ctx.save();
    if (phase === 'under') {
        for (const m of shown) {
            const x1 = u.valToPos(Math.max(m.a, lo), 'x', true), x2 = u.valToPos(Math.min(m.b, hi), 'x', true);
            if (x2 - x1 >= 3) { ctx.globalAlpha = 0.14; ctx.fillStyle = color(m); ctx.fillRect(x1, top, x2 - x1, h); }
            ctx.globalAlpha = 0.8; ctx.strokeStyle = color(m); ctx.lineWidth = r;
            ctx.setLineDash(m.kind === 'command' ? [3 * r, 3 * r] : []);
            for (const x of [m.a >= lo ? x1 : null, x2 - x1 >= 3 && m.b <= hi ? x2 : null]) {
                if (x == null) continue;
                ctx.beginPath(); ctx.moveTo(x, top); ctx.lineTo(x, top + h); ctx.stroke();
            }
        }
        ctx.restore();
        return;
    }
    ctx.font = `${10 * r}px system-ui, sans-serif`; ctx.textBaseline = 'top'; ctx.textAlign = 'left';
    const spots = pgbPlaceLabels(
        shown.map(m => ({ x: u.valToPos(Math.max(m.a, lo), 'x', true), w: ctx.measureText(m.label).width })),
        u.bbox.left + u.bbox.width, 3 * r);
    // A halo of the card's colour keeps a label readable over the bars.
    ctx.lineWidth = 3 * r; ctx.lineJoin = 'round';
    ctx.strokeStyle = resolvePgbColor('var(--card-bg)');
    shown.forEach((m, i) => {
        const spot = spots[i];
        if (!spot) return; // no room: the tooltip still names it
        const y = top + 2 * r + spot.row * 12 * r;
        ctx.strokeText(m.label, spot.l, y);
        ctx.fillStyle = color(m);
        ctx.fillText(m.label, spot.l, y);
    });
    ctx.restore();
}

// pgbPlaceLabels lays out the marker labels, in the order of their lines
// ({x, w}: the line's position, the label's width): each starts at its
// own line, right of it or left where the plot ends first (edge), and
// moves down a row while it would cross the next line or another label,
// three rows at most. A label with no room is left out (null).
export function pgbPlaceLabels(items, edge, gap) {
    const placed = [];
    return items.map((it, i) => {
        const next = items.slice(i + 1).map(n => n.x).find(n => n > it.x + 1) ?? Infinity;
        const right = it.x + gap + it.w <= edge;
        const l = right ? it.x + gap : it.x - gap - it.w, rt = l + it.w;
        for (let row = 0; row < 3; row++) {
            const crossesNext = right && rt >= next - gap;
            const free = placed.every(p => p.row !== row || rt < p.l - gap || l > p.rt + gap);
            if (free && (!crossesNext || row > 0)) {
                const spot = { l, rt, row };
                placed.push(spot);
                return spot;
            }
        }
        return null;
    });
}

// pgbBarsTooltip states the bucket under the cursor: its bounds, each
// shown series, the snapshots it groups and the events that fall in it.
function pgbBarsTooltip() {
    let tip = null;
    const hms = s => new Date(s * 1000).toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
    // A bucket's bounds carry their date when the chart spans several days.
    const stamp = (s, dated) => (dated ? new Date(s * 1000).toLocaleDateString('en-GB', { day: 'numeric', month: 'short' }) + ' ' : '') + hms(s);
    return {
        hooks: {
            init: u => { tip = document.createElement('div'); tip.className = 'chart-tooltip'; tip.style.display = 'none'; u.over.appendChild(tip); },
            setCursor: u => {
                const i = u.cursor.idx, g = u._pgbBuckets;
                if (i == null || !g || !g[i]) { tip.style.display = 'none'; return; }
                const p = g[i];
                const dated = new Date(g[0].a * 1000).toDateString() !== new Date(g[g.length - 1].b * 1000).toDateString();
                let rows = `<div style="font-weight:600;margin-bottom:2px;">${stamp(p.a, dated)} → ${stamp(p.b, dated)}</div>`;
                u._pgbSeries.forEach((s, k) => {
                    if (!u._vis[k]) return;
                    const avg = p.n > 1 && p[s.key + '_avg'] !== undefined ? ` worst, ${s.tip(p[s.key + '_avg'])} avg` : '';
                    rows += `<div><span style="display:inline-block;width:8px;height:8px;background:${s.c};border-radius:2px;margin-right:5px;"></span>${s.label}: ${s.tip(p[s.key])}${avg}</div>`;
                });
                if (p.n > 1) rows += `<div style="opacity:.75">${p.n} snapshots</div>`;
                for (const m of u._pgbMarks || []) {
                    if (m.a > p.a && m.a <= p.b) rows += `<div>${m.label}${m.detail ? ': ' + m.detail.replace(/[&<>]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;' }[c])) : ''}</div>`;
                }
                tip.innerHTML = rows;
                tip.style.display = 'block';
                tip.style.left = Math.max(0, Math.min(u.valToPos((p.a + p.b) / 2, 'x'), u.over.clientWidth - 170)) + 'px';
                tip.style.top = '4px';
            },
        },
    };
}

// createPgBouncerBarsChart draws one pgBouncer chart from its spec:
// { points: [{t, ...stats}], period, events, series: [{key, label, color,
// fmt}] (one or two), ownAxis (second series on a right-hand axis),
// mirror (second series below the axis), logAuto (timing) }. Used inline
// (buildAllCharts) and in the expand modal.
export function createPgBouncerBarsChart(containerId, spec, options = {}) {
    const container = document.getElementById(containerId);
    if (!container || !spec || !spec.points || spec.points.length === 0) return null;
    clearPreviousChart(containerId, container);

    const height = options.height || 200;
    const interval = options.interval !== undefined ? options.interval : (chartIntervalMap.get(containerId) ?? defaultInterval);
    const g = pgbBucketize(spec.points, spec.period, pgbBucketSize(spec.points, spec.period, interval));
    const ser = spec.series.map(s => ({ ...s, c: resolvePgbColor(s.color), tip: pgbValueFmt(s.fmt), axis: pgbAxisFmt(s.fmt) }));
    const two = ser.length === 2, twoAxes = two && !!spec.ownAxis, mirror = two && !!spec.mirror;
    const lg = !!spec.logAuto && pgbNeedsLog(spec.points, ser.map(s => s.key));
    const V = (p, k) => (lg ? Math.log10(1 + (p[k] || 0)) : (p[k] || 0));
    // The title says when the scale is logarithmic, in the card and in the
    // expanded view.
    const title = containerId === 'modal-chart-container'
        ? document.getElementById('modalChartTitle')
        : container.closest('.chart-container')?.querySelector('.subsection-title');
    if (title && spec.logAuto && title.firstChild?.nodeType === 3) {
        const base = title.firstChild.textContent.replace(/ \(log scale\)$/, '');
        title.firstChild.textContent = base + (lg ? ' (log scale)' : '');
    }
    const maxOf = k => Math.max(lg ? 0.5 : 1e-9, ...g.map(p => V(p, k)));
    const shared = Math.max(...ser.map(s => maxOf(s.key)));
    const scaleOf = i => (twoAxes && i === 1 ? 'b' : 'y');
    // Byte axes step in powers of two, so their ticks read 512 KB/s, 1 MB/s.
    const binary = [1, 2, 4, 8, 16, 32, 64, 128, 256, 512];
    const byteIncrs = [0, 1, 2, 3].flatMap(e => binary.map(x => x * Math.pow(1024, e)));
    const yAxis = (s, scale, side) => ({
        ...(s.fmt === 'bytes' ? { incrs: byteIncrs } : {}),
        scale, side, stroke: twoAxes ? s.c : '#888', grid: scale === 'y' ? { stroke: '#8881' } : { show: false }, ticks: { show: false }, gap: 2,
        size: pgbAxisWidth, values: (u, vals) => vals.map(v => s.axis(Math.abs(v))),
        ...(lg ? pgbLogAxis(maxOf(s.key)) : {}),
    });

    const opts = {
        width: container.clientWidth || 300,
        height,
        cursor: { drag: { x: true, y: false, setScale: true }, bind: { dblclick: () => null }, points: { show: false } },
        legend: { show: false },
        scales: {
            x: { time: true, range: (u, min, max) => [min, max] },
            y: { range: () => mirror ? [-shared * 1.1, shared * 1.1] : [0, (twoAxes ? maxOf(ser[0].key) : shared) * 1.1] },
            ...(twoAxes ? { b: { range: () => [0, maxOf(ser[1].key) * 1.1] } } : {}),
        },
        axes: [
            { stroke: '#888', grid: { stroke: '#8881' }, ticks: { show: false }, gap: PGB_X_GAP, space: pgbXSpace, size: (u) => timeAxisSize(u) + PGB_X_GAP, values: timeAxisValues },
            yAxis(ser[0], 'y', 3),
            ...(twoAxes ? [yAxis(ser[1], 'b', 1)] : []),
        ],
        series: [{}, ...ser.map((s, i) => ({ label: s.label, scale: scaleOf(i), stroke: 'transparent', points: { show: false }, paths: () => null }))],
        plugins: [pgbBarsTooltip()],
        hooks: {
            // Set before the first draw, which the constructor runs.
            init: [u => {
                u._pgbBuckets = g; u._pgbSeries = ser; u._pgbMarks = pgbMarkers(spec.events);
                // A redraw (a bucket change) keeps what the legend hides.
                u._vis = ser.map((s, i) => !document.querySelector(`[data-chart="${containerId}"][data-series="${i}"]`)?.classList.contains('disabled'));
            }],
            draw: [u => {
                const ctx = u.ctx;
                ctx.save();
                pgbDrawMarkers(u, 'under');
                const shown = ser.map((s, i) => i).filter(i => u._vis[i]);
                for (const p of g) {
                    const x1 = u.valToPos(p.a, 'x', true), x2 = u.valToPos(p.b, 'x', true);
                    const total = Math.max(2, (x2 - x1) * 0.8), mid = (x1 + x2) / 2;
                    if (mirror) {
                        const y0 = u.valToPos(0, 'y', true), r = Math.min(2, total / 4);
                        if (u._vis[0] && p[ser[0].key] > 0) drawRoundedTopBar(ctx, mid, total, y0, Math.min(u.valToPos(p[ser[0].key], 'y', true), y0 - 1), r, ser[0].c);
                        if (u._vis[1] && p[ser[1].key] > 0) {
                            // Below the axis: the same bar, flipped.
                            const y1 = Math.max(u.valToPos(-p[ser[1].key], 'y', true), y0 + 1);
                            ctx.save(); ctx.translate(0, 2 * y0); ctx.scale(1, -1);
                            drawRoundedTopBar(ctx, mid, total, y0, 2 * y0 - y1, r, ser[1].c);
                            ctx.restore();
                        }
                        continue;
                    }
                    const w = shown.length === 2 ? Math.max(1, total / 2 - 1) : total, r = Math.min(2, w / 4);
                    shown.forEach((i, k) => {
                        const v = V(p, ser[i].key);
                        if (!(v > 0)) return;
                        const y0 = u.valToPos(0, scaleOf(i), true), y1 = u.valToPos(v, scaleOf(i), true);
                        const cx = shown.length === 2 ? (k === 0 ? mid - w / 2 - 1 : mid + w / 2 + 1) : mid;
                        drawRoundedTopBar(ctx, cx, w, y0, Math.min(y1, y0 - 1), r, ser[i].c);
                    });
                }
                if (mirror) {
                    const y0 = u.valToPos(0, 'y', true);
                    ctx.strokeStyle = '#888'; ctx.lineWidth = 1;
                    ctx.beginPath(); ctx.moveTo(u.bbox.left, y0); ctx.lineTo(u.bbox.left + u.bbox.width, y0); ctx.stroke();
                }
                pgbDrawMarkers(u, 'over');
                ctx.restore();
            }],
        },
    };

    const xs = g.map(p => (p.a + p.b) / 2);
    const chart = new uPlot(opts, [xs, ...ser.map(s => g.map(p => V(p, s.key)))], container);
    // The window takes in the events drawn, so a shutdown logged after the
    // last snapshot still shows.
    const marks = pgbMarkers(spec.events);
    const x0 = Math.min(g[0].a, ...marks.map(m => m.a));
    const x1 = Math.max(g[g.length - 1].b, ...marks.map(m => (Number.isFinite(m.b) ? m.b : m.a)));
    chart._originalXRange = [x0, x1];
    chart.setScale('x', { min: x0, max: x1 });
    const ro = new ResizeObserver(() => chart.setSize({ width: container.clientWidth || 300, height }));
    ro.observe(container);
    chart._ro = ro;
    charts.set(containerId, chart);
    if (containerId !== 'modal-chart-container') bindDblclickReset(chart, () => resetChartZoom(containerId));
    return chart;
}

// togglePgbSeries hides or shows one series of a two-series pgBouncer
// chart from its legend; the other then takes the bucket's whole width.
export function togglePgbSeries(chartId, i) {
    const chart = charts.get(chartId);
    if (!chart || !chart._vis) return;
    chart._vis[i] = !chart._vis[i];
    document.querySelector(`[data-chart="${chartId}"][data-series="${i}"]`)?.classList.toggle('disabled', !chart._vis[i]);
    chart.redraw();
}

// Cost map (uPlot port): log-log scatter of queries (count × avg duration).
// uPlot's native log distr (distr:3) silently aborts the first draw in this
// build, so instead the data is fed already log10-transformed onto LINEAR
// scales — same visual, and uPlot still owns the grid, 2D drag-zoom, reset and
// the expand modal. Axis ticks are placed at integer decades and formatted back
// to real units. A draw hook paints the iso-cumulative + Pareto diagonals and
// the colour-bucketed points (radius adapts to point count); a 2-point dummy
// series only anchors the scale ranges — nothing of it is drawn.
export function createCostMapChart(containerId, queries, options = {}) {
    const container = typeof containerId === 'string' ? document.getElementById(containerId) : containerId;
    if (!container) return null;

    const id = typeof containerId === 'string' ? containerId : container.id;
    // Destroy the previous instance (uPlot root + tooltip) so rebuilds
    // (e.g. on theme toggle) don't stack duplicate charts in the container.
    if (charts.has(id)) {
        const prev = charts.get(id);
        prev._ro?.disconnect();
        prev._tip?.remove();
        prev.destroy();
        charts.delete(id);
    }

    const pts = (queries || [])
        .filter(q => (q.count || 0) > 0 && (q.avg_time_ms || 0) > 0)
        .map(q => ({ id: q.id, type: q.type || q.query_type || '', count: q.count, avg: q.avg_time_ms, total: q.total_time_ms || q.count * q.avg_time_ms }));
    if (pts.length === 0) return null;

    // Log domains padded to half-decades, then the shorter axis is expanded so
    // X and Y carry the same number of decades — with a square plot that keeps
    // the iso-cumulative diagonals at 45°.
    const xs = pts.map(p => Math.log10(p.count));
    const ys = pts.map(p => Math.log10(p.avg));
    const hf = v => Math.floor(v * 2) / 2, hc = v => Math.ceil(v * 2) / 2;
    let logXMin = hf(safeMin(xs)), logXMax = Math.max(hc(safeMax(xs)), logXMin + 1);
    let logYMin = hf(safeMin(ys)), logYMax = Math.max(hc(safeMax(ys)), logYMin + 1);
    const range = Math.max(logXMax - logXMin, logYMax - logYMin);
    if (logXMax - logXMin < range) { const p = (range - (logXMax - logXMin)) / 2; logXMin -= p; logXMax += p; }
    if (logYMax - logYMin < range) { const p = (range - (logYMax - logYMin)) / 2; logYMin -= p; logYMax += p; }
    // Counts are integers >= 1, so the X axis must not drop below 10^0 = 1
    // (that would print meaningless sub-1 "0" ticks). Shift the whole X window
    // up if padding pushed it negative; count=1 then sits on the left edge and
    // the draw hook gives points an expanded clip so they aren't cut in half.
    if (logXMin < 0) { logXMax -= logXMin; logXMin = 0; }

    const css = v => getComputedStyle(document.documentElement).getPropertyValue(v).trim();
    const BUCKETS = [
        { upTo: 0.25, color: css('--primary') },
        { upTo: 0.50, color: css('--warning') },
        { upTo: 0.75, color: css('--danger') },
        { upTo: 1.01, color: css('--purple') },
    ];
    const tlogs = pts.map(p => Math.log10(p.total));
    const logTMin = safeMin(tlogs), logTMax = safeMax(tlogs);
    const colorFor = total => {
        const t = logTMax === logTMin ? 0 : (Math.log10(total) - logTMin) / (logTMax - logTMin);
        return (BUCKETS.find(b => t <= b.upTo) || BUCKETS[3]).color;
    };

    const density = Math.min(1, Math.max(0, (Math.log10(pts.length) - 1) / (Math.log10(2000) - 1)));
    const baseR = 4 - density * 2; // CSS px: ~4 (sparse) down to ~2 (dense)
    let hoverId = null;

    const fmtCount = v => v >= 1e6 ? (v / 1e6).toFixed(v >= 1e7 ? 0 : 1).replace(/\.0$/, '') + 'M'
        : v >= 1e3 ? (v / 1e3).toFixed(v >= 1e4 ? 0 : 1).replace(/\.0$/, '') + 'k' : String(Math.round(v));
    const fmtMs = v => v >= 3600000 ? (v / 3600000).toFixed(0) + 'h'
        : v >= 60000 ? (v / 60000).toFixed(0) + 'min'
            : v >= 1000 ? (v / 1000).toFixed(0) + 's'
                : v >= 1 ? v.toFixed(0) + 'ms' : v.toFixed(1) + 'ms';

    // Pareto thresholds: smallest per-query total T whose heavier queries sum
    // to frac of the grand total.
    const sortedTotals = pts.map(p => p.total).sort((a, b) => b - a);
    const grandTotal = sortedTotals.reduce((a, b) => a + b, 0);
    const topShare = frac => { let acc = 0; for (const t of sortedTotals) { acc += t; if (acc >= frac * grandTotal) return t; } return sortedTotals[sortedTotals.length - 1]; };

    // Coordinates: scales are linear over log10 values, so real value v maps via
    // log10(v) through valToPos. Scale min/max are in log space.
    const drawCostMap = u => {
        const ctx = u.ctx, b = u.bbox;
        // u.bbox and valToPos(...,true) are in device pixels; uPlot does not
        // scale the context, so every hard-coded size (radius, line width,
        // font) must be multiplied by pxRatio to render at the intended CSS
        // size — without this, points were ~half size on retina.
        const dpr = u.pxRatio || window.devicePixelRatio || 1;
        const X = v => u.valToPos(Math.log10(v), 'x', true);
        const Y = v => u.valToPos(Math.log10(v), 'y', true);
        const xMin = Math.pow(10, u.scales.x.min), xMax = Math.pow(10, u.scales.x.max);
        const yMax = Math.pow(10, u.scales.y.max);
        ctx.save();
        ctx.beginPath();
        ctx.rect(b.left, b.top, b.width, b.height);
        ctx.clip();

        const diagonal = (T, stroke, width, dash, opacity, label, labelColor) => {
            ctx.save();
            ctx.globalAlpha = opacity;
            ctx.strokeStyle = stroke;
            ctx.lineWidth = width * dpr;
            ctx.setLineDash(dash.map(d => d * dpr));
            ctx.beginPath();
            ctx.moveTo(X(xMin), Y(T / xMin));
            ctx.lineTo(X(xMax), Y(T / xMax));
            ctx.stroke();
            ctx.setLineDash([]);
            if (label) {
                let lx = xMax, ly = T / xMax;
                if (Math.log10(ly) > Math.log10(yMax)) { ly = yMax; lx = T / yMax; }
                ctx.globalAlpha = 1;
                ctx.fillStyle = labelColor;
                ctx.font = 'italic ' + (10 * dpr) + 'px system-ui';
                ctx.textAlign = 'right';
                ctx.fillText(label, X(lx) - 5 * dpr, Y(ly) - 4 * dpr);
            }
            ctx.restore();
        };
        const muted = css('--text-muted'), success = css('--success');
        [[1000, '1s'], [60000, '1min'], [3600000, '1h'], [86400000, '1d']].forEach(([T, l]) =>
            diagonal(T, muted, 0.7, [4, 3], 0.5, l, muted));
        if (grandTotal > 0 && pts.length > 1) {
            const t1 = topShare(0.01), t10 = topShare(0.10);
            diagonal(t1, success, 1.1, [], 0.75, 'top 1%', success);
            if (Math.abs(Math.log10(t10) - Math.log10(t1)) > 0.05) diagonal(t10, success, 1.1, [6, 2], 0.75, 'top 10%', success);
        }

        ctx.restore(); // end diagonal clip (strict bbox)

        // Points get a clip expanded by their radius so boundary points (e.g.
        // count=1 on the left edge) render whole instead of being sliced.
        const m = (baseR * 1.8 + 2) * dpr;
        ctx.save();
        ctx.beginPath();
        ctx.rect(b.left - m, b.top - m, b.width + 2 * m, b.height + 2 * m);
        ctx.clip();
        const bg = css('--bg'), textc = css('--text');
        for (const p of pts) {
            const hovered = p.id === hoverId;
            ctx.beginPath();
            ctx.arc(X(p.count), Y(p.avg), (hovered ? baseR * 1.8 : baseR) * dpr, 0, Math.PI * 2);
            ctx.fillStyle = colorFor(p.total);
            ctx.globalAlpha = hovered ? 1 : 0.85;
            ctx.fill();
            ctx.globalAlpha = 1;
            ctx.lineWidth = (hovered ? 1.5 : 0.5) * dpr;
            ctx.strokeStyle = hovered ? textc : bg;
            ctx.stroke();
        }
        ctx.restore();
    };

    // Decade ticks: integer log values within the visible range.
    const decadeSplits = (u, axisIdx, scaleMin, scaleMax) => {
        const out = [];
        for (let d = Math.ceil(scaleMin); d <= Math.floor(scaleMax); d++) out.push(d);
        return out;
    };
    const text = css('--text');
    const initW = container.clientWidth || 320;
    const opts = {
        width: initW,
        height: options.height || initW,
        cursor: { drag: { x: true, y: true, setScale: true }, bind: { dblclick: () => null } },
        select: { show: true },
        legend: { show: false },
        scales: {
            x: { range: (u, min, max) => [min, max] },
            y: { range: (u, min, max) => [min, max] },
        },
        axes: [
            { scale: 'x', stroke: text, font: '10px system-ui', size: 28, grid: { stroke: css('--border'), width: 0.5 }, ticks: { show: false }, splits: decadeSplits, values: (u, vals) => vals.map(v => fmtCount(Math.pow(10, v))) },
            { scale: 'y', stroke: text, font: '10px system-ui', size: 40, grid: { stroke: css('--border'), width: 0.5 }, ticks: { show: false }, splits: decadeSplits, values: (u, vals) => vals.map(v => fmtMs(Math.pow(10, v))) },
        ],
        series: [
            {},
            { scale: 'y', paths: () => null, points: { show: false } },
        ],
        hooks: { draw: [drawCostMap] },
    };

    const chart = new uPlot(opts, [[logXMin, logXMax], [logYMin, logYMax]], container);
    charts.set(id, chart);
    chart._cmXRange = [logXMin, logXMax];
    chart._cmYRange = [logYMin, logYMax];
    bindDblclickReset(chart, () => resetCostMapZoom(id));

    // Cross-highlight bridge (inline chart only — the modal has no table next
    // to it). highlightQuery (app.js) calls this to enlarge the matching point
    // when a table row is hovered; the point's own hover calls highlightQuery
    // the other way. costMapHighlight never calls back, so there is no loop.
    // Enabled explicitly by the caller (the inline builder passes
    // crossHighlight:true; the modal builder omits it) instead of sniffing id.
    const bridge = options.crossHighlight === true;
    if (bridge) {
        window.costMapHighlight = (qid, on) => {
            const v = on ? qid : null;
            if (hoverId !== v) { hoverId = v; chart.redraw(); }
        };
    }

    // Keep the iso-cumulative diagonals at a true 45°: X and Y already span the
    // same number of decades, so the plot AREA must be square. Resize the chart
    // so bbox is square (fits the smaller available dimension) and centre it —
    // this matters most in the wide expand modal.
    chart.root.style.margin = '0 auto';
    const squarePlot = () => {
        const availW = container.clientWidth || initW;
        const availH = options.height || availW;
        const dpr = chart.pxRatio || window.devicePixelRatio || 1;
        const gx = chart.width - chart.bbox.width / dpr;  // left+right gutters (CSS px)
        const gy = chart.height - chart.bbox.height / dpr; // top+bottom gutters
        const side = Math.max(80, Math.min(availW - gx, availH - gy));
        const w = Math.round(side + gx), h = Math.round(side + gy);
        if (w !== chart.width || h !== chart.height) chart.setSize({ width: w, height: h });
    };
    squarePlot();

    // Click a point to open its detail modal (canvas hit-test, nearest point).
    chart.over.addEventListener('click', e => {
        const r = chart.over.getBoundingClientRect();
        const mx = e.clientX - r.left, my = e.clientY - r.top;
        let best = null, bd = Infinity;
        for (const p of pts) {
            const dx = chart.valToPos(Math.log10(p.count), 'x', false) - mx;
            const dy = chart.valToPos(Math.log10(p.avg), 'y', false) - my;
            const d = dx * dx + dy * dy;
            if (d < bd) { bd = d; best = p; }
        }
        if (best && Math.sqrt(bd) <= baseR + 6 && window.showQueryModal) window.showQueryModal(best.id);
    });
    // Hover: enlarge the nearest point, show a tooltip, switch the cursor.
    if (getComputedStyle(container).position === 'static') container.style.position = 'relative';
    const tip = document.createElement('div');
    tip.style.cssText = 'position:absolute;pointer-events:none;display:none;background:var(--bg);border:1px solid var(--border);border-radius:4px;padding:3px 6px;font:11px system-ui;color:var(--text);box-shadow:0 2px 8px rgba(0,0,0,.18);z-index:5;white-space:nowrap;';
    container.appendChild(tip);
    chart._tip = tip;
    const nearest = (mx, my) => {
        let best = null, bd = (baseR + 6) * (baseR + 6);
        for (const p of pts) {
            const dx = chart.valToPos(Math.log10(p.count), 'x', false) - mx;
            const dy = chart.valToPos(Math.log10(p.avg), 'y', false) - my;
            const d = dx * dx + dy * dy;
            if (d <= bd) { bd = d; best = p; }
        }
        return best;
    };
    let lastNid = null;
    const setHover = (nid, scroll) => {
        if (nid === lastNid) return;
        if (bridge && window.highlightQuery) {
            // Route through highlightQuery so the matching table row highlights
            // (and scrolls into view); it calls back costMapHighlight to enlarge
            // the point. Guarded by lastNid so it fires only on change.
            if (lastNid) window.highlightQuery(lastNid, false);
            if (nid) window.highlightQuery(nid, true, scroll);
        } else if (hoverId !== nid) {
            hoverId = nid; chart.redraw();
        }
        lastNid = nid;
    };
    chart.over.addEventListener('mousemove', e => {
        const r = chart.over.getBoundingClientRect();
        const mx = e.clientX - r.left, my = e.clientY - r.top;
        const p = nearest(mx, my);
        chart.over.style.cursor = p ? 'pointer' : 'default';
        setHover(p ? p.id : null, true);
        if (p) {
            tip.innerHTML = (p.type ? p.type + ' · ' : '') + p.count + '× · avg ' + fmtMs(p.avg) + ' · cumulated ' + fmtMs(p.total);
            tip.style.display = 'block';
            let left = chart.over.offsetLeft + mx + 12;
            let top = chart.over.offsetTop + my + 12;
            if (left + tip.offsetWidth > container.clientWidth) left = container.clientWidth - tip.offsetWidth - 2;
            tip.style.left = left + 'px';
            tip.style.top = top + 'px';
        } else {
            tip.style.display = 'none';
        }
    });
    chart.over.addEventListener('mouseleave', () => {
        tip.style.display = 'none';
        setHover(null, false);
    });

    const ro = new ResizeObserver(() => { if (container.clientWidth > 0) squarePlot(); });
    ro.observe(container);
    chart._ro = ro;
    return chart;
}

// Reset a cost-map chart to its auto-fit (log-space) domain on both axes.
export function resetCostMapZoom(id) {
    const chart = charts.get(id);
    if (!chart || !chart._cmXRange) return;
    chart.setScale('x', { min: chart._cmXRange[0], max: chart._cmXRange[1] });
    chart.setScale('y', { min: chart._cmYRange[0], max: chart._cmYRange[1] });
}

// Create large time chart for modal
export function createTimeChartLarge(container, timestamps, options = {}) {
    if (!timestamps?.length) return null;

    const height = options.height || 350;
    // Parse and store times in seconds for consistency
    const times = timestamps.map(t => new Date(t).getTime() / 1000).filter(t => !isNaN(t)).sort((a, b) => a - b);
    if (times.length === 0) return null;

    const [minT, maxT] = periodSpan(times[0], times[times.length - 1]);
    const interval = options.interval !== undefined ? options.interval : modalInterval;

    // Initial binning
    const { xData, yData, median } = binTimestamps(times, minT, maxT, interval);

    // Resolve CSS variable to actual color for canvas
    const resolveColor = (c) => {
        if (c && c.startsWith('var(')) {
            const varName = c.slice(4, -1);
            return getComputedStyle(document.documentElement).getPropertyValue(varName).trim() || '#5a9bd5';
        }
        return c || '#5a9bd5';
    };
    const baseColor = resolveColor(options.color) || resolveColor('var(--chart-bar)');
    const textColor = resolveColor('var(--text)');
    const borderColor = resolveColor('var(--border)');

    return makeBarChart({
        variant: 'large',
        container,
        width: container.clientWidth || 1100,
        height,
        axes: [
            { stroke: textColor, grid: { stroke: borderColor, width: 1 }, size: 50, font: '12px sans-serif', ticks: { stroke: borderColor } },
            { stroke: textColor, grid: { stroke: borderColor, width: 1 }, size: 50, font: '12px sans-serif', ticks: { stroke: borderColor } }
        ],
        baseColor,
        getMedianColor: () => textColor,
        radiusCap: 4,
        xData, yData,
        tooltipPlugin: tooltipPlugin(),
        enableSelect: true,
        rebinProp: '_times',
        rebinValue: times,
        rebinFn: binTimestamps,
        minT, maxT, interval, median,
    });
}

// Create large duration chart for modal
export function createDurationChartLarge(container, executions, options = {}) {
    if (!executions?.length) return null;

    const sorted = [...executions].sort((a, b) => a.t - b.t);
    const [minT, maxT] = periodSpan(sorted[0].t, sorted[sorted.length - 1].t);
    const interval = options.interval ?? 0;
    const height = options.height || 350;

    const { xData, yData, median } = binDurations(sorted, minT, maxT, interval);

    const resolveColor = (c) => {
        if (c && c.startsWith('var(')) {
            const varName = c.slice(4, -1);
            return getComputedStyle(document.documentElement).getPropertyValue(varName).trim() || '#5a9bd5';
        }
        return c;
    };
    const baseColor = resolveColor(options.color) || getComputedStyle(document.documentElement).getPropertyValue('--chart-bar').trim() || '#5a9bd5';
    const textColor = resolveColor('var(--text)');
    const borderColor = resolveColor('var(--border)');

    function durationTooltipPlugin() {
        let tooltip = null;
        return {
            hooks: {
                init: u => {
                    tooltip = document.createElement('div');
                    tooltip.className = 'chart-tooltip';
                    tooltip.style.display = 'none';
                    u.over.appendChild(tooltip);
                },
                setCursor: u => {
                    const { idx } = u.cursor;
                    if (idx == null) { tooltip.style.display = 'none'; return; }
                    const data0 = u.data?.[0];
                    const data1 = u.data?.[1];
                    if (!data0 || !data1 || idx < 0 || idx >= data0.length) {
                        tooltip.style.display = 'none';
                        return;
                    }
                    const x = data0[idx];
                    const y = data1[idx];
                    if (!Number.isFinite(x) || !Number.isFinite(y)) {
                        tooltip.style.display = 'none';
                        return;
                    }
                    const left = u.valToPos(x, 'x');
                    const top = u.valToPos(y, 'y');
                    if (!Number.isFinite(left) || !Number.isFinite(top)) {
                        tooltip.style.display = 'none';
                        return;
                    }
                    const d = new Date(x * 1000);
                    const timeStr = d.toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', hour12: false });
                    const durStr = y >= 60 ? `${(y/60).toFixed(1)}m` : `${y.toFixed(1)}s`;
                    tooltip.innerHTML = `${timeStr} · ${durStr}`;
                    tooltip.style.display = 'block';
                    tooltip.style.left = Math.min(left, u.over.clientWidth - 100) + 'px';
                    tooltip.style.top = Math.max(0, top - 40) + 'px';
                }
            }
        };
    }

    return makeBarChart({
        variant: 'large',
        container,
        width: container.clientWidth || 1100,
        height,
        axes: [
            { stroke: textColor, grid: { stroke: borderColor, width: 1 }, size: 50, font: '12px sans-serif', ticks: { stroke: borderColor } },
            { stroke: textColor, grid: { stroke: borderColor, width: 1 }, size: 50, font: '12px sans-serif', ticks: { stroke: borderColor },
              values: (u, vals) => vals.map(v => v >= 60 ? `${(v/60).toFixed(0)}m` : `${v.toFixed(0)}s`) }
        ],
        baseColor,
        getMedianColor: () => resolveColor('var(--text-muted)'),
        radiusCap: 4,
        xData, yData,
        tooltipPlugin: durationTooltipPlugin(),
        enableSelect: true,
        rebinProp: '_executions',
        rebinValue: sorted,
        rebinFn: binDurations,
        minT, maxT, interval, median,
    });
}

// Create large combined SQL chart for modal
export function createCombinedSQLChartLarge(container, rawData, options = {}) {
    if (!rawData?.times?.length) return null;

    const { times, executions } = rawData;
    const [minT, maxT] = periodSpan(times[0], times[times.length - 1]);
    const interval = options.interval ?? 0;
    const height = options.height || 350;

    const { xData, countData, durationData: y2Data, medianCount } = binCombinedData(times, executions, minT, maxT, interval);

    const resolveColor = (c) => {
        if (c && c.startsWith('var(')) {
            const varName = c.slice(4, -1);
            return getComputedStyle(document.documentElement).getPropertyValue(varName).trim() || '#5a9bd5';
        }
        return c;
    };
    const countColor = resolveColor('var(--chart-bar)');
    const durationColor = resolveColor('var(--accent)');
    const textColor = resolveColor('var(--text)');
    const borderColor = resolveColor('var(--border)');
    const mutedColor = resolveColor('var(--text-muted)');

    function combinedTooltipPlugin() {
        let tooltip = null;
        return {
            hooks: {
                init: u => {
                    tooltip = document.createElement('div');
                    tooltip.className = 'chart-tooltip';
                    tooltip.style.display = 'none';
                    u.over.appendChild(tooltip);
                },
                setCursor: u => {
                    if (u._resampling) { tooltip.style.display = 'none'; return; }
                    const { idx } = u.cursor;
                    const xd = u.data[0];
                    const countY = u.data[1];
                    const durY = u.data[2];
                    if (idx == null || !xd || idx < 0 || idx >= xd.length) {
                        tooltip.style.display = 'none';
                        return;
                    }
                    const x = xd[idx];
                    const count = countY[idx];
                    const dur = durY[idx];
                    if (x === undefined || !Number.isFinite(x)) {
                        tooltip.style.display = 'none';
                        return;
                    }
                    const d = new Date(x * 1000);
                    const timeStr = d.toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', hour12: false });
                    const durStr = dur >= 60 ? `${(dur/60).toFixed(1)}m` : `${dur.toFixed(1)}s`;
                    tooltip.innerHTML = `${timeStr} · ${fmt(count)} queries · ${durStr}`;
                    const left = u.valToPos(x, 'x');
                    const topCount = u.valToPos(count, 'y', true);
                    const topDur = u.valToPos(dur, 'duration', true);
                    const top = Math.min(topCount, topDur);
                    tooltip.style.display = 'block';
                    tooltip.style.left = Math.min(left, u.over.clientWidth - 140) + 'px';
                    tooltip.style.top = Math.max(0, top - 40) + 'px';
                }
            }
        };
    }

    return makeDualAxisChart({
        variant: 'large',
        container,
        width: container.clientWidth || 1100,
        height,
        axes: [
            { stroke: textColor, grid: { stroke: borderColor, width: 1 }, size: 50, font: '12px sans-serif', ticks: { stroke: borderColor } },
            { stroke: countColor, grid: { stroke: borderColor, width: 1 }, size: 50, font: '12px sans-serif', ticks: { stroke: borderColor }, side: 3 },
            { scale: 'duration', stroke: durationColor, grid: { show: false }, size: 50, font: '12px sans-serif', ticks: { stroke: borderColor }, side: 1,
              values: (u, vals) => vals.map(v => v >= 60 ? `${(v/60).toFixed(0)}m` : `${v.toFixed(0)}s`) }
        ],
        y2Scale: 'duration',
        y2Label: 'Duration',
        countColor, y2Color: durationColor, mutedColor,
        radiusCap: 3, minBarWidth: 4,
        xData, countData, y2Data, medianCount,
        tooltipPlugin: combinedTooltipPlugin(),
        sourceProp: '_rawData',
        sourceValue: rawData,
        rebinFn: (source, newMin, newMax, iv) => {
            const r = binCombinedData(source.times, source.executions, newMin, newMax, iv);
            return { xData: r.xData, countData: r.countData, y2Data: r.durationData, medianCount: r.medianCount };
        },
        rebinDebounce: true,
        minT, maxT, interval,
    });
}

// Create large combined temp files chart for modal
export function createCombinedTempFilesChartLarge(container, events, options = {}) {
    if (!events || events.length === 0) return null;

    // Parse events
    const parsedEvents = events.map(e => ({
        ts: new Date(e.timestamp).getTime() / 1000,
        size: parseSizeToBytes(e.size)
    })).filter(x => !isNaN(x.ts)).sort((a, b) => a.ts - b.ts);

    if (parsedEvents.length === 0) return null;

    const [minT, maxT] = periodSpan(parsedEvents[0].ts, parsedEvents[parsedEvents.length - 1].ts);
    const interval = options.interval !== undefined ? options.interval : 0;

    const { xData, countData, sizeData: y2Data, medianCount } = binTempFilesData(parsedEvents, minT, maxT, interval);

    const resolveColor = (c) => {
        if (c && c.startsWith('var(')) {
            const varName = c.slice(4, -1);
            return getComputedStyle(document.documentElement).getPropertyValue(varName).trim() || '#5a9bd5';
        }
        return c;
    };
    const countColor = resolveColor('var(--chart-bar)');
    const sizeColor = resolveColor('var(--accent)');
    const textColor = resolveColor('var(--text)');
    const borderColor = resolveColor('var(--border)');
    const mutedColor = resolveColor('var(--text-muted)');

    function tempFilesTooltipPlugin() {
        let tooltip = null;
        return {
            hooks: {
                init: u => {
                    tooltip = document.createElement('div');
                    tooltip.className = 'chart-tooltip';
                    tooltip.style.display = 'none';
                    u.over.appendChild(tooltip);
                },
                setCursor: u => {
                    if (u._resampling) { tooltip.style.display = 'none'; return; }
                    const { idx } = u.cursor;
                    const xd = u.data[0];
                    const countY = u.data[1];
                    const sizeY = u.data[2];
                    if (idx == null || !xd || idx < 0 || idx >= xd.length) {
                        tooltip.style.display = 'none';
                        return;
                    }
                    const x = xd[idx];
                    const count = countY[idx];
                    const size = sizeY[idx];
                    if (x === undefined || !Number.isFinite(x)) {
                        tooltip.style.display = 'none';
                        return;
                    }
                    const d = new Date(x * 1000);
                    const timeStr = d.toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', hour12: false });
                    let parts = [timeStr];
                    if (u._seriesVisible.count) parts.push(`${Math.round(count)} files`);
                    if (u._seriesVisible.size) parts.push(fmtBytesPrecise(size));
                    tooltip.innerHTML = parts.join(' · ');
                    const left = u.valToPos(x, 'x');
                    tooltip.style.display = 'block';
                    tooltip.style.left = Math.min(left, u.over.clientWidth - 140) + 'px';
                    tooltip.style.top = '10px';
                }
            }
        };
    }

    return makeDualAxisChart({
        variant: 'large',
        container,
        width: container.clientWidth || 600,
        height: options.height || 350,
        axes: [
            {
                stroke: textColor,
                grid: { stroke: borderColor, width: 1 },
                ticks: { stroke: borderColor },
                values: timeAxisValues,
                size: timeAxisSize,
                font: '11px system-ui'
            },
            {
                stroke: countColor,
                grid: { stroke: borderColor, width: 1, dash: [4, 4] },
                ticks: { stroke: borderColor },
                size: 50,
                font: '11px system-ui',
                side: 3,
                label: 'Count',
                labelSize: 14,
                labelFont: '11px system-ui'
            },
            {
                scale: 'size',
                stroke: sizeColor,
                grid: { show: false },
                ticks: { stroke: borderColor },
                size: 60,
                font: '11px system-ui',
                side: 1,
                label: 'Size',
                labelSize: 14,
                labelFont: '11px system-ui',
                values: (u, vals) => vals.map(v => fmtBytesShort(v))
            }
        ],
        y2Scale: 'size',
        y2Label: 'Size',
        countColor, y2Color: sizeColor, mutedColor,
        radiusCap: 3, minBarWidth: 6,
        xData, countData, y2Data, medianCount,
        tooltipPlugin: tempFilesTooltipPlugin(),
        sourceProp: '_events',
        sourceValue: parsedEvents,
        rebinFn: (source, newMin, newMax, iv) => {
            const r = binTempFilesData(source, newMin, newMax, iv);
            return { xData: r.xData, countData: r.countData, y2Data: r.sizeData, medianCount: r.medianCount };
        },
        rebinDebounce: false,
        minT, maxT, interval,
    });
}

// Create large concurrent chart for modal
export function createConcurrentChartLarge(container, sessions, options = {}) {
    const logStartT = options.logStart ? new Date(options.logStart).getTime() : null;
    const events = [];
    sessions.forEach(s => {
        const start = new Date(s.s).getTime();
        const end = new Date(s.e).getTime();
        if (!isNaN(start) && !isNaN(end)) {
            const pre = logStartT ? (start < logStartT) : false;
            events.push({ time: start, delta: 1, pre });
            events.push({ time: end, delta: -1, pre });
        }
    });
    if (events.length === 0) return null;

    events.sort((a, b) => a.time - b.time || b.delta - a.delta);

    const [minT, maxT] = periodSpan(events[0].time / 1000, events[events.length - 1].time / 1000);
    const interval = options.interval !== undefined ? options.interval : modalInterval;

    // Initial binning
    // A period wider than the log (the day still running) stays empty past it.
    const dataEnd = options.logEnd ? new Date(options.logEnd).getTime() / 1000 + 1 || Infinity : Infinity;
    const rebinSessions = (ev, a, b, i) => binConcurrentSessions(ev, a, b, i, dataEnd);
    const { xData, yData, yPre, median } = rebinSessions(events, minT, maxT, interval);

    // Resolve CSS variable to actual color for canvas
    const resolveColor = (c) => {
        if (c && c.startsWith('var(')) {
            const varName = c.slice(4, -1);
            return getComputedStyle(document.documentElement).getPropertyValue(varName).trim() || '#5a9bd5';
        }
        return c || '#5a9bd5';
    };
    const baseColor = resolveColor(options.color) || resolveColor('var(--accent)');
    const textColor = resolveColor('var(--text)');
    const borderColor = resolveColor('var(--border)');
    const height = options.height || 350;

    const multiDay = (maxT - minT) > 86400;

    const chart = makeBarChart({
        variant: 'large',
        container,
        width: container.clientWidth || 1100,
        height,
        axes: [
            {
                stroke: textColor, grid: { stroke: borderColor, width: 1 }, size: multiDay ? 60 : 50, font: '12px sans-serif', ticks: { stroke: borderColor },
                values: concurrentAxisTickValues(multiDay)
            },
            { stroke: textColor, grid: { stroke: borderColor, width: 1 }, size: 50, font: '12px sans-serif', ticks: { stroke: borderColor } }
        ],
        baseColor,
        getMedianColor: () => textColor,
        radiusCap: 4,
        xData, yData, yPre,
        tooltipPlugin: sessionsTooltipPlugin(),
        enableSelect: true,
        rebinProp: '_events',
        rebinValue: events,
        rebinFn: rebinSessions,
        minT, maxT, interval, median,
    });

    if (chart) {
        if (options.logStart) {
            const t = new Date(options.logStart).getTime() / 1000;
            if (!isNaN(t)) chart._logStart = t;
        }
        if (options.logEnd) {
            const t = new Date(options.logEnd).getTime() / 1000;
            if (!isNaN(t)) chart._logEnd = t;
        }
    }
    return chart;
}

// Create large stacked checkpoint chart for modal
export function createCheckpointChartLarge(container, data, options = {}) {
    if (!data?.all || data.all.length === 0) return null;

    const height = options.height || 350;

    // Parse all timestamps for range calculation
    const allTimes = data.all.map(t => new Date(t).getTime() / 1000).filter(t => !isNaN(t)).sort((a, b) => a - b);
    if (allTimes.length === 0) return null;

    // Parse type-specific timestamps
    const typeData = {
        time: (data.types?.time || []).map(t => new Date(t).getTime() / 1000).filter(t => !isNaN(t)),
        wal: (data.types?.wal || []).map(t => new Date(t).getTime() / 1000).filter(t => !isNaN(t)),
        other: (data.types?.other || []).map(t => new Date(t).getTime() / 1000).filter(t => !isNaN(t))
    };

    const [minT, maxT] = periodSpan(allTimes[0], allTimes[allTimes.length - 1]);
    const interval = options.interval !== undefined ? options.interval : modalInterval;

    // Initial binning
    const { xData, series } = binCheckpointsByType(typeData, minT, maxT, interval);

    // Resolve CSS variable to actual color for canvas
    const resolveColor = (c) => {
        if (c && c.startsWith('var(')) {
            const varName = c.slice(4, -1);
            return getComputedStyle(document.documentElement).getPropertyValue(varName).trim() || '#5a9bd5';
        }
        return c || '#5a9bd5';
    };

    // Colors for checkpoint types
    const colors = {
        time: resolveColor('var(--chart-bar)'),
        wal: getComputedStyle(document.documentElement).getPropertyValue('--accent').trim() || '#f47920',
        other: '#909399' // gray
    };
    const textColor = resolveColor('var(--text)');
    const borderColor = resolveColor('var(--border)');

    // Tooltip for modal
    const tooltip = document.createElement('div');
    tooltip.className = 'chart-tooltip';
    tooltip.style.cssText = 'position:absolute;display:none;padding:6px 10px;background:var(--bg);border:1px solid var(--border);border-radius:4px;font-size:12px;pointer-events:none;z-index:100;white-space:nowrap;box-shadow:0 2px 8px rgba(0,0,0,0.15);';

    const checkpointTooltipPlugin = () => ({
        hooks: {
            init: u => {
                u.root.querySelector('.u-over').appendChild(tooltip);
            },
            setCursor: u => {
                if (u._resampling) { tooltip.style.display = 'none'; return; }
                const { idx, left, top } = u.cursor;
                const data0 = u.data[0];
                if (idx == null || !data0 || idx < 0 || idx >= data0.length) {
                    tooltip.style.display = 'none';
                    return;
                }
                const x = data0[idx];
                if (x === undefined || !Number.isFinite(x)) {
                    tooltip.style.display = 'none';
                    return;
                }
                const timeVal = u.data[1][idx] || 0;
                const xlogVal = u.data[2][idx] || 0;
                const otherVal = u.data[3][idx] || 0;
                const total = timeVal + xlogVal + otherVal;
                if (total === 0) {
                    tooltip.style.display = 'none';
                    return;
                }
                const d = new Date(x * 1000);
                const timeStr = d.toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', hour12: false });
                let parts = [];
                if (timeVal > 0) parts.push(`<span style="color:${colors.time}">${timeVal} timed</span>`);
                if (xlogVal > 0) parts.push(`<span style="color:${colors.wal}">${xlogVal} WAL</span>`);
                const otherLabel = data.warningsOnly ? 'warning' : 'other';
                if (otherVal > 0) parts.push(`<span style="color:${colors.other}">${otherVal} ${otherLabel}</span>`);
                tooltip.innerHTML = `<strong>${timeStr}</strong><br>${parts.join(' · ')}`;
                tooltip.style.display = 'block';
                const ttWidth = tooltip.offsetWidth;
                const ttHeight = tooltip.offsetHeight;
                const chartWidth = u.bbox.width;
                let ttLeft = left - ttWidth / 2;
                if (ttLeft < 0) ttLeft = 0;
                if (ttLeft + ttWidth > chartWidth) ttLeft = chartWidth - ttWidth;
                tooltip.style.left = ttLeft + 'px';
                tooltip.style.top = (top - ttHeight - 10) + 'px';
            }
        }
    });

    const opts = {
        width: container.clientWidth || 1100,
        height: height,
        cursor: { drag: { x: true, y: false, setScale: true }, bind: { dblclick: () => null } },
        select: { show: true },
        legend: { show: false },
        scales: {
            x: { time: true },
            y: { range: (u, min, max) => [0, Math.max(Math.ceil(max), 2)] }
        },
        axes: [
            { stroke: textColor, grid: { stroke: borderColor, width: 1 }, size: 50, font: '12px sans-serif', ticks: { stroke: borderColor } },
            { stroke: textColor, grid: { stroke: borderColor, width: 1 }, size: 50, font: '12px sans-serif', ticks: { stroke: borderColor }, incrs: [1, 2, 5, 10, 20, 50, 100], values: (u, vals) => vals.map(v => Number.isInteger(v) ? v : '') }
        ],
        series: [
            {},
            { fill: 'transparent', stroke: 'transparent', width: 0, points: { show: false }, paths: () => null },
            { fill: 'transparent', stroke: 'transparent', width: 0, points: { show: false }, paths: () => null },
            { fill: 'transparent', stroke: 'transparent', width: 0, points: { show: false }, paths: () => null }
        ],
        plugins: [checkpointTooltipPlugin()],
        hooks: {
            draw: [u => {
                const ctx = u.ctx;
                const xd = u.data[0];
                const timeSeries = u.data[1];
                const xlogSeries = u.data[2];
                const otherSeries = u.data[3];
                const barWidth = Math.max(2, (u.bbox.width / xd.length) * 0.75);
                const radius = Math.min(4, barWidth / 3);
                const y0 = u.valToPos(0, 'y', true);

                // Draw stacked bars: other (bottom), xlog (middle), time (top)
                for (let i = 0; i < xd.length; i++) {
                    const x = u.valToPos(xd[i], 'x', true);
                    let yBottom = y0;

                    // Draw other (bottom)
                    const otherVal = otherSeries[i] || 0;
                    if (otherVal > 0) {
                        const yTop = u.valToPos(otherVal, 'y', true);
                        const h = yBottom - yTop;
                        ctx.fillStyle = colors.other;
                        ctx.fillRect(x - barWidth/2, yTop, barWidth, h);
                        yBottom = yTop;
                    }

                    // Draw xlog (middle)
                    const xlogVal = xlogSeries[i] || 0;
                    if (xlogVal > 0) {
                        const yTop = yBottom - (y0 - u.valToPos(xlogVal, 'y', true));
                        const h = yBottom - yTop;
                        ctx.fillStyle = colors.wal;
                        ctx.fillRect(x - barWidth/2, yTop, barWidth, h);
                        yBottom = yTop;
                    }

                    // Draw time (top) with rounded corners
                    const timeVal = timeSeries[i] || 0;
                    if (timeVal > 0) {
                        const yTop = yBottom - (y0 - u.valToPos(timeVal, 'y', true));
                        ctx.fillStyle = colors.time;
                        ctx.beginPath();
                        ctx.moveTo(x - barWidth/2, yBottom);
                        ctx.lineTo(x - barWidth/2, yTop + radius);
                        ctx.quadraticCurveTo(x - barWidth/2, yTop, x - barWidth/2 + radius, yTop);
                        ctx.lineTo(x + barWidth/2 - radius, yTop);
                        ctx.quadraticCurveTo(x + barWidth/2, yTop, x + barWidth/2, yTop + radius);
                        ctx.lineTo(x + barWidth/2, yBottom);
                        ctx.closePath();
                        ctx.fill();
                    }
                }
            }],
            setScale: [u => {
                if (!u._typeData || u._resampling) return;
                const xScale = u.scales.x;
                const newMin = xScale.min;
                const newMax = xScale.max;
                if (newMin == null || newMax == null) return;

                const rangeChanged = !u._lastRange || Math.abs(u._lastRange[0] - newMin) > 1 || Math.abs(u._lastRange[1] - newMax) > 1;
                if (rangeChanged) {
                    u._lastRange = [newMin, newMax];
                    const { xData: newX, series: newSeries } = binCheckpointsByType(u._typeData, newMin, newMax, u._interval);
                    u._resampling = true;
                    u.setData([newX, newSeries.time, newSeries.wal, newSeries.other], false);
                    u._resampling = false;
                    // Force batch/commit cycle to reset cursor state
                    u.batch(() => {
                        u.setScale('x', { min: newMin, max: newMax });
                    });
                }
            }]
        }
    };

    const chart = new uPlot(opts, [xData, series.time, series.wal, series.other], container);

    // Store data for re-sampling
    chart._typeData = typeData;
    chart._interval = interval;
    chart._originalXRange = [minT, maxT];
    chart._lastRange = null;
    chart.setScale('x', { min: minT, max: maxT });

    return chart;
}

// Close modal
export function closeChartModal() {
    document.getElementById('chartModal').classList.remove('active');
    document.body.style.overflow = '';
    // Undo cost-map-specific modal tweaks so the next chart opens normally.
    const content = document.querySelector('#chartModal .chart-modal-content');
    if (content) content.classList.remove('cm-square');
    const sel = document.getElementById('modalBucketSelect');
    if (sel) sel.style.display = '';
    if (modalChart) {
        modalChart.destroy();
        modalChart = null;
    }
    modalChartId = null;
}

// Update modal interval
export function updateModalInterval(intervalValue) {
    modalInterval = parseInt(intervalValue);
    renderModalChart();
}

// Reset modal zoom and re-sample to original range
export function resetModalZoom() {
    if (modalChart && modalChart._cmXRange) {
        // Cost map: reset both log axes to the auto-fit domain.
        modalChart.setScale('x', { min: modalChart._cmXRange[0], max: modalChart._cmXRange[1] });
        modalChart.setScale('y', { min: modalChart._cmYRange[0], max: modalChart._cmYRange[1] });
        return;
    }
    if (modalChart && modalChart._originalXRange) {
        const [min, max] = modalChart._originalXRange;
        // Clear lastRange to force re-sampling
        modalChart._lastRange = null;
        modalChart.setScale('x', { min, max });
    }
}

// Open the cost map in the shared chart modal, sized square (the plot is
// square, so a square window wastes no space). Sets modalChart so the modal's
// Reset/Export/close act on it.
export function openCostMapModal(srcId, title) {
    const data = chartData.get(srcId);
    if (!data) return;
    document.getElementById('modalChartTitle').textContent = title;
    const sel = document.getElementById('modalBucketSelect');
    if (sel) sel.style.display = 'none';
    const content = document.querySelector('#chartModal .chart-modal-content');
    if (content) content.classList.add('cm-square');
    document.getElementById('chartModal').classList.add('active');
    document.body.style.overflow = 'hidden';
    setTimeout(() => {
        const c = document.getElementById('modal-chart-container');
        c.innerHTML = '';
        // Leave room for the modal header + paddings (~200px) so the chart's
        // own bottom axis labels stay inside the body instead of being clipped.
        const side = Math.min(c.clientWidth || 480, Math.round(window.innerHeight - 200));
        modalChart = createCostMapChart('modal-chart-container', data.queries, { height: side });
    }, 50);
}

// Export chart as PNG (for modal chart)
export function exportChartPNG() {
    if (!modalChart) return;
    exportChartToPNG(modalChart, document.getElementById('modalChartTitle').textContent);
}

// Export any chart by ID
export function exportChartById(chartId, title) {
    const chart = charts.get(chartId);
    if (!chart) return;
    exportChartToPNG(chart, title);
}

// Common PNG export logic
function exportChartToPNG(chart, title) {
    const canvas = chart.root.querySelector('canvas');
    if (!canvas) return;
    const padding = 20;
    const titleHeight = 45;
    const bottomPadding = 40;

    // Create a new canvas with title on top, watermark at bottom
    const exportCanvas = document.createElement('canvas');
    const ctx = exportCanvas.getContext('2d');
    exportCanvas.width = canvas.width + padding * 2;
    exportCanvas.height = canvas.height + titleHeight + padding + bottomPadding;

    // Fill background based on theme
    const isDark = document.documentElement.getAttribute('data-theme') === 'dark';
    ctx.fillStyle = isDark ? '#21262d' : '#ffffff';
    ctx.fillRect(0, 0, exportCanvas.width, exportCanvas.height);

    // Draw title (top center)
    ctx.fillStyle = isDark ? '#e6edf3' : '#1f2328';
    ctx.font = 'bold 18px -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif';
    ctx.textAlign = 'center';
    ctx.fillText(title, exportCanvas.width / 2, padding + 25);

    // Draw the chart
    ctx.drawImage(canvas, padding, titleHeight + padding);

    // Watermark (bottom right)
    ctx.fillStyle = isDark ? '#8b949e' : '#656d76';
    ctx.font = '600 16px -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif';
    ctx.textAlign = 'right';
    ctx.fillText('quellog', exportCanvas.width - padding, exportCanvas.height - 15);

    // Download
    const link = document.createElement('a');
    const filename = title.replace(/[^a-z0-9]/gi, '_');
    link.download = `quellog_${filename}_${new Date().toISOString().slice(0,10)}.png`;
    link.href = exportCanvas.toDataURL('image/png');
    link.click();
}

// Keyboard handler for modal. Guarded so the module can be imported in a
// DOM-free environment (node --test) without a ReferenceError at load;
// in the browser this is always registered.
if (typeof document !== 'undefined') {
    document.addEventListener('keydown', (e) => {
        if (e.key === 'Escape' && document.getElementById('chartModal').classList.contains('active')) {
            closeChartModal();
        }
    });
}

// ---- pgBackRest charts ------------------------------------------------------
// Both read wall-clock dates ("2026-10-10 13:25:00", no zone) as local times,
// as the checkpoint chart does, so the axis shows the clock pgBackRest wrote.
// Marks a series cannot draw (bands, dots, ticks) are painted in hooks, and
// one tooltip names whatever is under the cursor.

const pgbrSec = d => (d ? new Date(d.replace(' ', 'T')).getTime() / 1000 : NaN);
const cssVar = name => getComputedStyle(document.documentElement).getPropertyValue(name).trim();

function pgbrDur(sec) {
    const s = Math.round(sec);
    if (s < 60) return `${s}s`;
    if (s < 3600) return `${Math.floor(s / 60)}m${String(s % 60).padStart(2, '0')}s`;
    return `${Math.floor(s / 3600)}h${String(Math.floor((s % 3600) / 60)).padStart(2, '0')}m`;
}

function pgbrTooltip(find) {
    let tip = null;
    return {
        hooks: {
            init: u => {
                tip = document.createElement('div');
                tip.className = 'chart-tooltip';
                tip.style.cssText = 'position:absolute;display:none;pointer-events:none;z-index:100;max-width:28rem;white-space:normal;';
                u.over.appendChild(tip);
            },
            setCursor: u => {
                const { left, top } = u.cursor;
                const text = left == null || left < 0 ? null : find(u, left, top);
                if (!text) { tip.style.display = 'none'; return; }
                tip.textContent = text;
                tip.style.display = 'block';
                const w = tip.offsetWidth;
                tip.style.left = Math.max(0, Math.min(left + 12, u.over.clientWidth - w)) + 'px';
                tip.style.top = Math.max(0, top - tip.offsetHeight - 8) + 'px';
            },
        },
    };
}

// pgbrAxisValues adds the seconds when the window is under ten minutes,
// where minute labels would repeat.
function pgbrAxisValues(u, vals) {
    const xs = u.scales.x;
    if (xs.max - xs.min >= 600) return timeAxisValues(u, vals);
    return vals.map(v => new Date(v * 1000).toLocaleTimeString('en-GB', { hour12: false }));
}

function pgbrChartBase(container, containerId, data, options, extra) {
    clearPreviousChart(containerId, container);
    const text = cssVar('--text');
    const opts = {
        width: container.clientWidth || 300,
        height: options.height || 150,
        cursor: { drag: { x: true, y: false, setScale: true }, bind: { dblclick: () => null }, points: { show: false }, y: false },
        select: { show: true },
        legend: { show: false },
        scales: { x: { time: true, range: () => [data.t0, data.t1] }, ...extra.scales },
        axes: [
            { stroke: text, grid: { show: false }, ticks: { show: false }, values: pgbrAxisValues, size: timeAxisSize, font: '10px system-ui' },
            ...extra.axes,
        ],
        series: extra.series,
        plugins: [pgbrTooltip(extra.find)],
        hooks: extra.hooks,
    };
    const chart = new uPlot(opts, extra.data, container);
    charts.set(containerId, chart);
    bindDblclickReset(chart, () => resetChartZoom(containerId));
    chart._originalXRange = [data.t0, data.t1];
    chart.setScale('x', { min: data.t0, max: data.t1 });
    const ro = new ResizeObserver(() => {
        if (container.clientWidth > 0) chart.setSize({ width: container.clientWidth, height: opts.height });
    });
    ro.observe(container);
    chart._ro = ro;
    return chart;
}

// createPgbrBackupChart draws each backup that succeeded as two bars, its
// duration (log scale, left axis) and its size (linear, right axis, as Temp
// File Activity's size), and each failed or killed one as a translucent band
// over the time it ran. data: { t0, t1, backups: [{ start, end, durMs, size,
// kind: 'ok' | 'failed' | 'killed', tip }] } with wall-clock dates.
export function createPgbrBackupChart(containerId, data, options = {}) {
    const container = typeof containerId === 'string' ? document.getElementById(containerId) : containerId;
    if (!container || !data?.backups?.length) return null;
    const id = typeof containerId === 'string' ? containerId : container.id;
    const all = data.backups.map(b => ({ ...b, t: pgbrSec(b.start), e: pgbrSec(b.end) })).filter(b => !isNaN(b.t));
    const ok = all.filter(b => b.kind === 'ok').sort((a, b) => a.t - b.t);
    const bad = all.filter(b => b.kind !== 'ok');
    const log = s => Math.log10(1 + s);
    const maxDur = Math.max(1, ...ok.map(b => b.durMs / 1000));
    const maxSize = Math.max(0, ...ok.map(b => b.size || 0));
    const durColor = cssVar('--chart-bar'), sizeColor = cssVar('--accent');
    const BAR = 6;
    const durTicks = [0, 1, 10, 60, 600, 3600, 36000].filter(s => s <= maxDur * 1.05);
    return pgbrChartBase(container, id, { t0: pgbrSec(data.t0), t1: pgbrSec(data.t1) }, options, {
        data: [ok.map(b => b.t), ok.map(b => log(b.durMs / 1000)), ok.map(b => b.size || 0)],
        scales: {
            y: { range: () => [0, log(maxDur) * 1.05] },
            size: { range: () => [0, (maxSize || 1) * 1.05] },
        },
        axes: [
            { stroke: cssVar('--text'), grid: { show: false }, ticks: { show: false }, size: 40, font: '10px system-ui',
              splits: () => durTicks.map(log), values: (u, vals) => vals.map(v => pgbrDur(Math.pow(10, v) - 1)) },
            { scale: 'size', side: 1, stroke: sizeColor, grid: { show: false }, ticks: { show: false }, size: 56, font: '10px system-ui',
              values: (u, vals) => vals.map(v => (maxSize ? fmtBytesShort(v) : '')) },
        ],
        series: [
            {},
            { paths: () => null, points: { show: false }, stroke: 'transparent' },
            { scale: 'size', paths: () => null, points: { show: false }, stroke: 'transparent' },
        ],
        hooks: {
            drawClear: [u => {
                // Failed and killed runs: bands over the time they ran, under the bars.
                const ctx = u.ctx, top = u.bbox.top, h = u.bbox.height;
                for (const b of bad) {
                    const x1 = u.valToPos(b.t, 'x', true);
                    const x2 = isNaN(b.e) ? x1 : u.valToPos(b.e, 'x', true);
                    const red = b.kind !== 'killed';
                    ctx.fillStyle = red ? 'rgba(220, 53, 69, 0.22)' : 'rgba(144, 147, 153, 0.22)';
                    ctx.fillRect(x1, top, Math.max(2 * devicePixelRatio, x2 - x1), h);
                    ctx.fillStyle = red ? 'rgba(220, 53, 69, 0.6)' : 'rgba(144, 147, 153, 0.7)';
                    ctx.fillRect(x1, top, devicePixelRatio, h);
                }
            }],
            draw: [u => {
                const ctx = u.ctx, y0 = u.valToPos(0, 'y', true), w = BAR * devicePixelRatio;
                for (let i = 0; i < u.data[0].length; i++) {
                    const x = u.valToPos(u.data[0][i], 'x', true);
                    const yd = u.valToPos(u.data[1][i], 'y', true);
                    ctx.fillStyle = durColor;
                    ctx.fillRect(x - w - devicePixelRatio, yd, w, Math.max(3 * devicePixelRatio, y0 - yd));
                    if (u.data[2][i]) {
                        const ys = u.valToPos(u.data[2][i], 'size', true);
                        ctx.fillStyle = sizeColor;
                        ctx.fillRect(x + devicePixelRatio, ys, w, Math.max(2 * devicePixelRatio, y0 - ys));
                    }
                }
            }],
        },
        find: (u, left) => {
            const near = ok.map(b => ({ b, d: Math.abs(u.valToPos(b.t, 'x') - left) })).filter(x => x.d <= BAR + 2).sort((a, b) => a.d - b.d)[0];
            if (near) return near.b.tip;
            const t = u.posToVal(left, 'x');
            const band = bad.find(b => t >= b.t - 1 && t <= (isNaN(b.e) ? b.t : b.e) + 1 || Math.abs(u.valToPos(b.t, 'x') - left) <= 3);
            return band ? band.tip : null;
        },
    });
}

// createPgbrWalChart draws the segments pushed, cumulated per stanza as
// stepped lines, over the archiving outages (amber bands, red when still
// failing at the end), the WAL lost (red lines), the failed pushes (red dots
// on the baseline) and PostgreSQL's archive_command failures (violet ticks
// on the top edge). data: { t0, t1, series: [{ name, dates }], outages:
// [{ start, end, open, tip }], lost, failedPushes, pgFailures: [{ date, tip }] }.
export function createPgbrWalChart(containerId, data, options = {}) {
    const container = typeof containerId === 'string' ? document.getElementById(containerId) : containerId;
    if (!container || !data?.series?.length) return null;
    const id = typeof containerId === 'string' ? containerId : container.id;
    const t0 = pgbrSec(data.t0), t1 = pgbrSec(data.t1);
    const series = data.series.map(s => ({ name: s.name, times: s.dates.map(pgbrSec).filter(t => !isNaN(t)).sort((a, b) => a - b) }));
    const xs = [...new Set([t0, ...series.flatMap(s => s.times), t1])].sort((a, b) => a - b);
    const cols = series.map(s => {
        let i = 0;
        return xs.map(x => { while (i < s.times.length && s.times[i] <= x) i++; return i; });
    });
    const max = Math.max(1, ...cols.map(c => c[c.length - 1]));
    const palette = ['--chart-bar', '--accent', '--purple', '--success'].map(cssVar);
    const marks = list => (list || []).map(m => ({ ...m, t: pgbrSec(m.date) })).filter(m => !isNaN(m.t));
    const outages = (data.outages || []).map(o => ({ ...o, t: pgbrSec(o.start), e: pgbrSec(o.end) })).filter(o => !isNaN(o.t));
    const lost = marks(data.lost), failed = marks(data.failedPushes), pg = marks(data.pgFailures);
    const danger = cssVar('--danger'), purple = cssVar('--purple');
    const dpr = devicePixelRatio;
    return pgbrChartBase(container, id, { t0, t1 }, options, {
        data: [xs, ...cols],
        scales: { y: { range: () => [0, max * 1.08] } },
        axes: [{ stroke: cssVar('--text'), grid: { show: false }, ticks: { show: false }, size: 34, font: '10px system-ui',
                 values: (u, vals) => vals.map(v => (Number.isInteger(v) ? v : '')) }],
        series: [{}, ...series.map((s, i) => ({ stroke: palette[i % palette.length], width: 1.8, paths: uPlot.paths.stepped({ align: 1 }), points: { show: false } }))],
        hooks: {
            drawClear: [u => {
                const ctx = u.ctx, top = u.bbox.top, h = u.bbox.height;
                for (const o of outages) {
                    const x1 = u.valToPos(o.t, 'x', true), x2 = u.valToPos(isNaN(o.e) ? o.t : o.e, 'x', true);
                    ctx.fillStyle = o.open ? 'rgba(220, 53, 69, 0.14)' : 'rgba(229, 165, 75, 0.2)';
                    ctx.fillRect(x1, top, Math.max(2 * dpr, x2 - x1), h);
                }
            }],
            draw: [u => {
                const ctx = u.ctx, top = u.bbox.top, h = u.bbox.height, y0 = top + h;
                ctx.fillStyle = danger;
                for (const m of lost) ctx.fillRect(u.valToPos(m.t, 'x', true) - dpr, top, 2 * dpr, h);
                for (const m of failed) {
                    ctx.beginPath();
                    ctx.arc(u.valToPos(m.t, 'x', true), y0 - 4 * dpr, 3 * dpr, 0, 2 * Math.PI);
                    ctx.fill();
                }
                ctx.fillStyle = purple;
                for (const m of pg) ctx.fillRect(u.valToPos(m.t, 'x', true) - dpr, top, 2 * dpr, 9 * dpr);
            }],
        },
        find: (u, left, top) => {
            const near = list => list.map(m => ({ m, d: Math.abs(u.valToPos(m.t, 'x') - left) })).filter(x => x.d <= 4).sort((a, b) => a.d - b.d)[0]?.m;
            const h = u.bbox.height / dpr;
            const hit = near(lost) || (top > h - 14 && near(failed)) || (top < 14 && near(pg));
            if (hit) return hit.tip;
            const t = u.posToVal(left, 'x');
            const band = outages.find(o => t >= o.t && t <= (isNaN(o.e) ? o.t : o.e));
            if (band) return band.tip;
            const idx = u.cursor.idx;
            if (idx == null) return null;
            const when = new Date(xs[idx] * 1000).toLocaleTimeString('en-US', { hour12: false });
            return `${when} · ` + series.map((s, i) => `${s.name} ${cols[i][idx]}`).join(' · ') + ' ' + (data.verb || 'pushed');
        },
    });
}
