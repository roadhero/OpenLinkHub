// Mounted stand dashboard. Read-only: this page only ever issues GET requests,
// so closing or reloading it cannot affect cooling.
(function () {
    'use strict';

    var STATUS_URL = '../../api/stand/status';
    var POLL_MS = 2000;
    var FETCH_TIMEOUT_MS = 1500;
    var UNREACHABLE_FAILURES = 3;
    var UNREACHABLE_MS = 6000;
    var DIM_MS = 10000;
    var BLANK_MS = 60000;
    var TEN_MINUTES_MS = 600000;
    var UNREACHABLE_FIXTURE_AGE_MS = 14000;

    var DEFAULT_PROBE_LABEL = 'Stand temperature';
    var DEFAULT_TREND_TITLE = 'Stand probe';
    var UNSET_LABEL = 'Set Label'; // what the hub shows for a port nobody named
    var DASH = '\u2014';
    var NBSP = '\u00a0';

    // Plot geometry in stage pixels.
    var PLOT_LEFT = 82;
    var PLOT_RIGHT = 993;
    var LINE_RIGHT = 985;
    var PLOT_TOP = 336;
    // On the 600 px stage. A taller stage moves both down by its extra
    // height, less what the Raspberry Pi band takes of it (the stylesheet
    // gives the band 36 px of the full 168).
    var PLOT_BOTTOM_MIN = 436;
    var X_LABEL_BASELINE_MIN = 462;
    var STAGE_WIDTH = 1024;
    var STAGE_MIN_HEIGHT = 600;
    var STAGE_MAX_EXTRA = 168;
    var PI_BAND_MAX_GROWTH = 36;

    var FAULT_TEXT = {
        controllerOffline: 'Controller offline',
        starting: 'Starting up',
        probeUnavailable: 'Probe unavailable',
        fanStalled: 'Fan not turning',
        fanNoSignal: 'No fan signal',
        dataStale: 'Data stale'
    };

    // The Raspberry Pi band. Every string names the Pi, so none of them can be
    // read as a stand fault.
    var PI_FAULT_TEXT = {
        piUnavailable: 'Pi data unavailable',
        piCpuHot: 'Pi CPU hot',
        piCpuNoReading: 'No Pi CPU reading',
        piFanStalled: 'Pi fan not turning',
        piFanNoSignal: 'No Pi fan signal',
        piCpuWarm: 'Pi CPU warm',
        piDataStale: 'Pi data stale'
    };
    // Amber: monitoring lost or an early warning. The rest are hazards, red.
    var PI_WARNINGS = ['piUnavailable', 'piCpuWarm', 'piDataStale'];

    var params = new URLSearchParams(window.location.search);
    var fixtureName = params.get('fixture');
    var debug = params.get('debug') === '1';

    // The last good response and when it arrived, on the monotonic page clock.
    var last = null;
    var failures = 0;
    var lastGoodAt = performance.now();
    var frozenElapsedMs = null; // fixture mode: time does not pass
    var forcedUnreachable = false;

    function byId(id) {
        return document.getElementById(id);
    }

    // ---- formatting -------------------------------------------------------

    function formatAge(ms) {
        var seconds = Math.floor(ms / 1000);
        if (seconds < 60) {
            return seconds + ' s';
        }
        var minutes = Math.floor(seconds / 60);
        if (minutes < 60) {
            return minutes + ' min';
        }
        return Math.floor(minutes / 60) + ' h ' + (minutes % 60) + ' min';
    }

    function formatTemp(tempC) {
        return tempC.toFixed(1);
    }

    function formatRpm(rpm) {
        return String(rpm).replace(/\B(?=(\d{3})+(?!\d))/g, ',');
    }

    function percent(value) {
        return value + NBSP + '%';
    }

    // ---- view model -------------------------------------------------------

    // reading classifies one signal: 'live', 'held' (old but worth showing,
    // dimmed) or 'none'. ageMs is null when there has never been a valid read.
    function reading(valid, value, serverAgeMs, elapsedMs) {
        var ageMs = serverAgeMs === null ? null : serverAgeMs + elapsedMs;
        var state = 'none';
        if (value !== null && ageMs !== null) {
            if (valid && ageMs <= DIM_MS) {
                state = 'live';
            } else if (ageMs < BLANK_MS) {
                state = 'held';
            }
        }
        return { state: state, value: value, ageMs: ageMs };
    }

    function blankFigure() {
        return { value: DASH, blank: true, tone: 'dim', sub: '', subTone: 'muted' };
    }

    function tempFigure(data, probe, probeFault) {
        // A live reading is shown even while the fault lasts: the cooling loop
        // waits for 15 s of valid readings before it trusts the probe again.
        if (probe.state === 'live') {
            return { value: formatTemp(probe.value), tone: 'accent', sub: '', subTone: 'muted' };
        }
        if (probe.state === 'held' && !probeFault) {
            return {
                value: formatTemp(probe.value), tone: 'dim', held: true,
                sub: 'held \u00b7 ' + formatAge(probe.ageMs) + ' old', subTone: 'warn'
            };
        }
        var figure = blankFigure();
        var lastTemp = data.probe.lastValidTempC;
        figure.sub = lastTemp !== null && probe.ageMs !== null
            ? 'last ' + formatTemp(lastTemp) + NBSP + '°C \u00b7 ' + formatAge(probe.ageMs) + ' ago'
            : 'no reading yet';
        return figure;
    }

    function fanFigure(data, fan, stalled) {
        var duty = data.duty;
        if (stalled && fan.state === 'live') {
            return {
                value: formatRpm(fan.value), tone: 'fault',
                sub: duty.known ? 'requested ' + percent(duty.percent) : '', subTone: 'fault'
            };
        }
        if (fan.state === 'live') {
            var stopped = fan.value === 0 && duty.known && duty.percent === 0;
            return {
                value: formatRpm(fan.value), tone: 'text',
                sub: stopped ? (data.mode === 'manual' ? 'stopped' : 'stopped by curve') : '',
                subTone: 'muted'
            };
        }
        if (fan.state === 'held') {
            return {
                value: formatRpm(fan.value), tone: 'dim', held: true,
                sub: 'held \u00b7 ' + formatAge(fan.ageMs) + ' old', subTone: 'warn'
            };
        }
        var figure = blankFigure();
        figure.sub = 'no tach reading';
        return figure;
    }

    // offProbe is true when the fan follows a curve that reads something
    // other than a hub probe (the CPU, say): the temperature shown here is
    // then not what moves the fan. A service too old to report the curve's
    // sensor never triggers it, nor does the time before the first curve pass.
    function offProbe(data) {
        var cooling = data.cooling;
        return data.mode === 'automatic' && data.duty.source === 'curve' &&
            'sensorChannelId' in cooling && cooling.sensorChannelId == null;
    }

    function pwmFigure(data) {
        var duty = data.duty;
        if (!duty.known || duty.percent === null) {
            return blankFigure();
        }
        var figure = { value: String(duty.percent), tone: 'text', sub: '', subTone: 'muted' };
        if (!duty.confirmed) {
            figure.sub = 'not confirmed by DUO';
            figure.subTone = 'warn';
        } else if (duty.source === 'fallback') {
            figure.sub = 'fallback duty';
            figure.subTone = 'warn';
        } else if (duty.source === 'manual') {
            figure.sub = 'manual';
        } else if (offProbe(data)) {
            figure.sub = 'following another sensor';
        }
        return figure;
    }

    function modeFor(data, withBadge) {
        if (data.cooling.fallbackActive) {
            return { text: 'Fallback', tone: 'warn', dot: true };
        }
        if (data.mode === 'manual') {
            return { text: 'Manual', tone: 'warn', dot: true };
        }
        if (offProbe(data)) {
            // Next to a fault badge the long form does not fit; the colour
            // and the line under the PWM figure still say it.
            return { text: withBadge ? 'Auto' : 'Auto \u00b7 not on stand probe', tone: 'warn', dot: true };
        }
        // Automatic without a temperature input is not healthy: keep the
        // reported mode but take the accent colour away.
        return { text: 'Auto', tone: data.cooling.probeFault ? 'warn' : 'accent', dot: true };
    }

    function footerFor(probe, live) {
        if (live) {
            return { text: 'Updated ' + formatAge(Math.max(probe.ageMs, 1000)) + ' ago', tone: 'muted' };
        }
        if (probe.ageMs !== null) {
            return { text: 'Last valid sample ' + formatAge(probe.ageMs) + ' ago', tone: 'warn' };
        }
        return { text: 'No valid probe sample yet', tone: 'muted' };
    }

    function panelFor(fault, data, probe, elapsedMs) {
        var duty = data.duty;
        var lastTemp = data.probe.lastValidTempC;
        var panel = { title: FAULT_TEXT[fault], tone: 'fault', line1: '', line2: '' };

        if (fault === 'controllerOffline') {
            panel.line1 = 'The DUO is not answering over USB. Fan speed is not being controlled or measured.';
            panel.line2 = data.controller.lastReadAgeMs === null
                ? 'No contact since the service started.'
                : 'Last contact ' + formatAge(data.controller.lastReadAgeMs + elapsedMs) + ' ago.';
        } else if (fault === 'starting') {
            panel.tone = 'text';
            panel.line1 = 'Waiting for the first readings from the DUO.';
        } else if (fault === 'probeUnavailable') {
            if (data.cooling.fallbackActive) {
                panel.line1 = 'Fan held at fallback duty ' + percent(data.cooling.fallbackDuty) +
                    ' until the probe returns.';
            } else if (data.cooling.probeFault) {
                panel.line1 = 'Automatic cooling has no temperature input.';
            } else {
                // Not the cooling loop's verdict: the probe has simply never read.
                panel.line1 = 'No temperature reading from the stand probe.' +
                    (data.mode === 'manual' ? ' Fan speed is set manually.' : '');
            }
            // data.probe is the probe the curve reads. Only a valid reading
            // from that one means the cooling loop is about to recover.
            if (data.cooling.probeFault && probe.state === 'live') {
                panel.line2 = 'The probe is reading again. The curve resumes after 15 s of valid readings.';
            } else if (data.cooling.sensorChannelId != null && !data.probe.present) {
                panel.line2 = 'The curve reads probe channel ' + data.cooling.sensorChannelId +
                    ', where the DUO reports no probe.';
            } else if (lastTemp !== null && probe.ageMs !== null) {
                panel.line2 = 'Last valid reading ' + formatTemp(lastTemp) + NBSP + '°C, ' +
                    formatAge(probe.ageMs) + ' ago.';
            }
        } else if (fault === 'fanStalled') {
            panel.line1 = 'The DUO reports 0 RPM while ' +
                (duty.known ? percent(duty.percent) + ' is' : 'a duty above zero is') +
                ' requested. Check the fan and its cable.';
        } else if (fault === 'fanNoSignal') {
            panel.line1 = 'The DUO reports no speed reading on fan port 1. Speed is unknown.';
        }

        var second = data.faults[1];
        if (second && FAULT_TEXT[second]) {
            var also = 'Also: ' + FAULT_TEXT[second].toLowerCase() + '.';
            panel.line2 = panel.line2 ? panel.line2 + ' ' + also : also;
        }
        return panel;
    }

    function isObject(value) {
        return typeof value === 'object' && value !== null;
    }

    function numberOrNull(value) {
        return typeof value === 'number' && isFinite(value) ? value : null;
    }

    // piView builds the Raspberry Pi band, or returns null when there is none
    // to show: the service reports no Pi readings on a host without the Pi's
    // sensors. It depends only on data.pi and on whether the service answers:
    // stand and DUO faults never change it, and it never changes them.
    function piView(data, elapsedMs, unreachable) {
        if (!data || data.pi === undefined || data.pi === null) {
            return null;
        }
        var none = { value: DASH, blank: true, tone: 'dim' };
        var view = { cpu: none, fan: none, pwm: none };
        if (unreachable) {
            // The stand panel already says why; the band must not add a fault.
            view.status = { text: 'No data', tone: 'muted', pill: false };
            return view;
        }

        // A pi object that is not what the service documents is no reading:
        // the band says so instead of showing parts of it.
        var pi = data.pi;
        var wellFormed = isObject(pi) && Array.isArray(pi.faults) &&
            isObject(pi.cpu) && isObject(pi.fan) && isObject(pi.pwm);
        var ageMs = wellFormed && typeof pi.ageMs === 'number' ? pi.ageMs + elapsedMs : null;
        if (ageMs === null || ageMs >= BLANK_MS || pi.faults.indexOf('piUnavailable') !== -1) {
            view.status = { text: PI_FAULT_TEXT.piUnavailable, tone: 'warn', pill: true };
            return view;
        }
        var faults = pi.faults;

        var held = ageMs > DIM_MS;
        function figure(value, text, tone) {
            if (value === null) {
                return none;
            }
            return { value: text, tone: held ? 'dim' : tone, held: held };
        }
        var cpuTone = 'text';
        if (faults.indexOf('piCpuHot') !== -1) {
            cpuTone = 'fault';
        } else if (faults.indexOf('piCpuWarm') !== -1) {
            cpuTone = 'warn';
        }
        var stalled = faults.indexOf('piFanStalled') !== -1;
        var temp = numberOrNull(pi.cpu.tempC);
        var rpm = numberOrNull(pi.fan.rpm);
        var duty = numberOrNull(pi.pwm.percent);
        view.cpu = figure(temp, temp === null ? '' : formatTemp(temp), cpuTone);
        view.fan = figure(rpm, rpm === null ? '' : formatRpm(rpm), stalled ? 'fault' : 'text');
        view.pwm = figure(duty, String(duty), 'text');

        var fault = faults.length > 0 ? faults[0] : (held ? 'piDataStale' : null);
        if (fault !== null && PI_FAULT_TEXT[fault]) {
            view.status = {
                text: PI_FAULT_TEXT[fault],
                tone: PI_WARNINGS.indexOf(fault) !== -1 ? 'warn' : 'fault',
                pill: true
            };
        } else if (rpm === 0 && duty === 0) {
            view.status = { text: 'Pi fan idle', tone: 'muted', pill: false };
        } else {
            view.status = { text: 'Fan set by Pi firmware', tone: 'muted', pill: false };
        }
        return view;
    }

    // buildView turns the last response, the time since it arrived and the
    // reachability verdict into everything the page shows.
    function buildView(data, elapsedMs, unreachable) {
        var blank = {
            badge: null, temp: blankFigure(), fan: blankFigure(), pwm: blankFigure(), chart: null,
            pi: piView(data, elapsedMs, unreachable)
        };
        var probe = data
            ? reading(data.probe.valid, data.probe.valid ? data.probe.tempC : data.probe.lastValidTempC,
                data.probe.ageMs, elapsedMs)
            : { state: 'none', value: null, ageMs: null };

        if (unreachable) {
            blank.mode = { text: 'No data', tone: 'dim', dot: false };
            blank.conn = { text: 'Service unreachable', tone: 'fault' };
            blank.panel = {
                title: 'Service unreachable', tone: 'fault',
                line1: 'The dashboard cannot reach OpenLinkHub on this Pi. Cooling state is unknown.',
                line2: data ? 'Last contact ' + formatAge(elapsedMs) + ' ago. Retrying.'
                    : 'No contact since this page opened. Retrying.'
            };
            blank.footer = footerFor(probe, false);
            return blank;
        }
        if (!data) {
            blank.mode = { text: 'Starting', tone: 'dim', dot: false };
            blank.conn = { text: 'Connecting', tone: 'muted' };
            blank.panel = {
                title: 'Starting up', tone: 'text',
                line1: 'Waiting for the first response from OpenLinkHub.', line2: ''
            };
            blank.footer = footerFor(probe, false);
            return blank;
        }

        var fault = data.faults.length > 0 ? data.faults[0] : null;
        if (fault === 'controllerOffline' || fault === 'starting') {
            blank.mode = fault === 'starting'
                ? { text: 'Starting', tone: 'dim', dot: false }
                : { text: 'No control', tone: 'dim', dot: false };
            blank.conn = fault === 'starting'
                ? { text: 'Looking for DUO', tone: 'muted' }
                : { text: 'Controller offline', tone: 'fault' };
            blank.panel = panelFor(fault, data, probe, elapsedMs);
            blank.footer = footerFor(probe, false);
            return blank;
        }

        var fan = reading(data.fan.valid, data.fan.rpm, data.fan.ageMs, elapsedMs);
        var probeFault = data.faults.indexOf('probeUnavailable') !== -1;
        var stalled = data.faults.indexOf('fanStalled') !== -1;
        var probeLive = probe.state === 'live';

        // The page can see staleness the service cannot: time passing here.
        var locallyStale = (data.probe.present && probe.state !== 'live') ||
            (data.fan.present && fan.state !== 'live');
        if (fault === null && locallyStale) {
            fault = 'dataStale';
        }

        var isWarning = fault === 'dataStale';
        return {
            badge: fault ? { text: FAULT_TEXT[fault], tone: isWarning ? 'warn' : 'fault' } : null,
            mode: modeFor(data, fault !== null),
            conn: { text: 'DUO connected', tone: 'label' },
            temp: tempFigure(data, probe, probeFault),
            fan: fanFigure(data, fan, stalled),
            pwm: pwmFigure(data),
            panel: fault && !isWarning ? panelFor(fault, data, probe, elapsedMs) : null,
            chart: {
                history: data.history.tempC,
                liveTempC: probeLive ? probe.value : null,
                uptimeMs: data.serviceUptimeMs + elapsedMs
            },
            footer: footerFor(probe, probeLive),
            pi: blank.pi
        };
    }

    // trendTitle names the chart after the probe it plots, when the owner
    // named that probe. It never guesses a port number: the plotted probe is
    // whichever one the curve reads.
    function trendTitle(data) {
        var label = data ? data.probe.label : null;
        if (!label || label === UNSET_LABEL || label === DEFAULT_PROBE_LABEL) {
            return DEFAULT_TREND_TITLE;
        }
        return label;
    }

    // ---- chart ------------------------------------------------------------

    function yScale(values) {
        var low = 30;
        var span = 10;
        if (values.length > 0) {
            var min = Math.min.apply(null, values);
            var max = Math.max.apply(null, values);
            low = Math.floor((min - 1) / 5) * 5;
            span = 10;
            while (low + span < max + 1) {
                span += 10;
            }
        }
        return { low: low, span: span };
    }

    // gridFor chooses the horizontal gridlines for a plot of the given height:
    // how many intervals, and which lines carry a label. A taller plot gets
    // more lines at round temperatures rather than the same ones further apart.
    function gridFor(height) {
        if (height >= 220) {
            return { intervals: 10, labelEvery: 2 };
        }
        if (height >= 150) {
            return { intervals: 5, labelEvery: 1 };
        }
        return { intervals: 4, labelEvery: 2 };
    }

    // extraHeight is how much taller than 600 px the stage is; the stylesheet
    // sizes it from the viewport.
    function extraHeight() {
        return Math.max(0, byId('stage').clientHeight - STAGE_MIN_HEIGHT);
    }

    function chartMarkup(chart, extra) {
        var growth = extra - Math.round(extra * PI_BAND_MAX_GROWTH / STAGE_MAX_EXTRA);
        var PLOT_BOTTOM = PLOT_BOTTOM_MIN + growth;
        var X_LABEL_BASELINE = X_LABEL_BASELINE_MIN + growth;
        var history = chart.history.slice();
        var lastIndex = history.length - 1;
        // The current bucket is empty for a moment after each roll-over; a
        // live probe reading belongs in it.
        if (history[lastIndex] === null && chart.liveTempC !== null) {
            history[lastIndex] = chart.liveTempC;
        }

        var scale = yScale(history.filter(function (value) { return value !== null; }));
        var height = PLOT_BOTTOM - PLOT_TOP;
        function x(index) {
            return (PLOT_LEFT + index * (LINE_RIGHT - PLOT_LEFT) / lastIndex).toFixed(1);
        }
        function y(tempC) {
            var clamped = Math.min(Math.max(tempC, scale.low), scale.low + scale.span);
            return (PLOT_BOTTOM - (clamped - scale.low) / scale.span * height).toFixed(1);
        }

        var out = '<defs><linearGradient id="area" x1="0" y1="0" x2="0" y2="1">' +
            '<stop offset="0" stop-color="#61e4cf" stop-opacity="0.22"/>' +
            '<stop offset="1" stop-color="#61e4cf" stop-opacity="0"/></linearGradient></defs>';

        // Whole pixels, so every gridline is equally sharp at any height.
        var grid = gridFor(height);
        var line;
        for (line = 0; line <= grid.intervals; line++) {
            var gridY = Math.round(PLOT_TOP + line * height / grid.intervals);
            out += '<line class="grid" x1="' + PLOT_LEFT + '" x2="' + PLOT_RIGHT +
                '" y1="' + gridY + '" y2="' + gridY + '"/>';
        }
        for (line = 0; line <= grid.intervals; line += grid.labelEvery) {
            out += '<text class="axis" x="33" y="' + Math.round(PLOT_BOTTOM - line * height / grid.intervals) +
                '" dominant-baseline="central">' + (scale.low + line * scale.span / grid.intervals) + '°</text>';
        }
        ['\u221210 min', '\u22128', '\u22126', '\u22124', '\u22122', 'Now'].forEach(function (label, i) {
            var anchor = i === 0 ? 'start' : (i === 5 ? 'end' : 'middle');
            var labelX = PLOT_LEFT + i * (LINE_RIGHT - PLOT_LEFT) / 5;
            out += '<text class="axis" x="' + labelX.toFixed(1) + '" y="' + X_LABEL_BASELINE +
                '" text-anchor="' + anchor + '">' +
                label + '</text>';
        });

        // Runs of consecutive valid buckets; a null bucket breaks line and fill.
        var run = [];
        var firstValid = -1;
        function flush() {
            if (run.length === 1) {
                out += '<circle class="point" cx="' + x(run[0]) + '" cy="' + y(history[run[0]]) + '" r="1.5"/>';
            } else if (run.length > 1) {
                var points = run.map(function (index) { return x(index) + ',' + y(history[index]); });
                out += '<path fill="url(#area)" d="M' + points.join(' L') +
                    ' L' + x(run[run.length - 1]) + ',' + PLOT_BOTTOM +
                    ' L' + x(run[0]) + ',' + PLOT_BOTTOM + ' Z"/>';
                out += '<path class="line" d="M' + points.join(' L') + '"/>';
            }
            run = [];
        }
        history.forEach(function (value, index) {
            if (value === null) {
                flush();
                return;
            }
            if (firstValid === -1) {
                firstValid = index;
            }
            run.push(index);
        });
        flush();

        if (chart.liveTempC !== null) {
            out += '<circle class="halo" cx="' + x(lastIndex) + '" cy="' + y(history[lastIndex]) + '" r="10"/>';
            out += '<circle class="point" cx="' + x(lastIndex) + '" cy="' + y(history[lastIndex]) + '" r="6"/>';
        }

        // After a restart the left of the plot is empty: say why, if it fits.
        var emptyWidth = firstValid === -1 ? LINE_RIGHT - PLOT_LEFT : Number(x(firstValid)) - PLOT_LEFT;
        if (chart.uptimeMs < TEN_MINUTES_MS && emptyWidth >= 220) {
            out += '<text class="note" x="' + (PLOT_LEFT + 12) + '" y="' + (PLOT_TOP + 12.5) +
                '" dominant-baseline="central">Service started ' + formatAge(chart.uptimeMs) + ' ago</text>';
        }
        return out;
    }

    // ---- painting ---------------------------------------------------------

    function setTone(element, tone) {
        var className = element.className.replace(/\btone-\w+/g, '').trim();
        element.className = (className + ' tone-' + tone).trim();
    }

    function setText(element, text, tone) {
        if (element.textContent !== text) {
            element.textContent = text;
        }
        if (tone !== undefined) {
            setTone(element, tone);
        }
    }

    function paintFigure(id, figure) {
        var box = byId(id);
        setText(box.querySelector('.value'), figure.value, figure.tone);
        box.classList.toggle('blank', figure.blank === true);
        box.classList.toggle('held', figure.held === true);
        setText(byId(id + '-sub'), figure.sub, figure.subTone);
    }

    function paintPiFigure(id, figure) {
        var box = byId(id);
        setText(box.querySelector('.value'), figure.value, figure.tone);
        box.classList.toggle('blank', figure.blank === true);
    }

    function paintPi(pi) {
        byId('pi-band').hidden = pi === null;
        if (pi === null) {
            return;
        }
        paintPiFigure('pi-cpu', pi.cpu);
        paintPiFigure('pi-fan', pi.fan);
        paintPiFigure('pi-pwm', pi.pwm);
        var status = byId('pi-status');
        status.classList.toggle('pill', pi.status.pill);
        setText(status, pi.status.text, pi.status.tone);
    }

    function paint(view) {
        var badge = byId('badge');
        badge.hidden = view.badge === null;
        if (view.badge !== null) {
            setText(badge, view.badge.text, view.badge.tone);
        }
        setText(byId('mode-text'), view.mode.text);
        setTone(byId('mode'), view.mode.tone);
        byId('mode-dot').hidden = !view.mode.dot;
        setText(byId('conn'), view.conn.text, view.conn.tone);

        paintFigure('temp', view.temp);
        paintFigure('fan', view.fan);
        paintFigure('pwm', view.pwm);

        var panel = byId('panel');
        var trend = byId('trend');
        panel.hidden = view.panel === null;
        trend.hidden = view.panel !== null;
        if (view.panel !== null) {
            setText(byId('panel-title'), view.panel.title, view.panel.tone);
            setText(byId('panel-line1'), view.panel.line1);
            setText(byId('panel-line2'), view.panel.line2);
        } else {
            var extra = extraHeight();
            var plot = byId('plot');
            var viewBox = '0 0 ' + STAGE_WIDTH + ' ' + (STAGE_MIN_HEIGHT + extra);
            if (plot.getAttribute('viewBox') !== viewBox) {
                plot.setAttribute('viewBox', viewBox);
            }
            plot.innerHTML = chartMarkup(view.chart, extra);
        }

        paintPi(view.pi);

        setText(byId('footer-left'), view.footer.text, view.footer.tone);
    }

    // render never throws: the poll loop and the ticker both run through it,
    // and neither may stop. A document that cannot be drawn is dropped and
    // shown as no contact rather than left on screen looking current.
    function render() {
        try {
            draw();
        } catch (error) {
            console.error('stand: cannot draw the status document', error);
            last = null;
            failures = UNREACHABLE_FAILURES;
            try {
                draw();
            } catch (second) {
                console.error('stand: cannot draw the fallback view', second);
            }
        }
    }

    function draw() {
        var now = performance.now();
        var elapsedMs = 0;
        if (last !== null) {
            elapsedMs = frozenElapsedMs !== null ? frozenElapsedMs : now - last.at;
        }
        var unreachable = forcedUnreachable || failures >= UNREACHABLE_FAILURES ||
            now - lastGoodAt > UNREACHABLE_MS;
        paint(buildView(last ? last.data : null, elapsedMs, unreachable));
        // The owner's saved probe label, when the service knows one.
        setText(byId('temp-label'), (last && last.data.probe.label) || DEFAULT_PROBE_LABEL);
        setText(byId('trend-title'), trendTitle(last ? last.data : null));
    }

    // ---- data -------------------------------------------------------------

    function accept(body) {
        if (!body || !body.data || body.data.v !== 1) {
            throw new Error('unexpected status document');
        }
        last = { data: body.data, at: performance.now() };
        lastGoodAt = last.at;
        failures = 0;
    }

    // One request at a time: the next poll is scheduled only when this one
    // has settled, and a hung request is aborted well before that.
    function poll() {
        var controller = new AbortController();
        var timeout = setTimeout(function () { controller.abort(); }, FETCH_TIMEOUT_MS);

        fetch(STATUS_URL, { method: 'GET', cache: 'no-store', signal: controller.signal })
            .then(function (response) {
                if (response.status !== 200) {
                    throw new Error('status ' + response.status);
                }
                return response.json();
            })
            .then(accept)
            .catch(function () {
                // Any failure counts the same; the page shows it as unreachable.
                failures += 1;
            })
            .then(function () {
                clearTimeout(timeout);
                // Scheduled before drawing, so nothing in it can stop polling.
                setTimeout(poll, POLL_MS);
                render();
            });
    }

    // Fixtures load synchronously so the first paint is complete before the
    // load event; screenshots rely on that. Live mode never takes this path.
    function loadFixture(name) {
        var request = new XMLHttpRequest();
        request.open('GET', 'fixtures/' + encodeURIComponent(name) + '.json', false);
        try {
            request.send();
            if (request.status !== 200) {
                throw new Error('status ' + request.status);
            }
            accept(JSON.parse(request.responseText));
        } catch (error) {
            forcedUnreachable = true;
        }
    }

    // ---- self-check -------------------------------------------------------

    // In fixture mode anything that does not fit paints a magenta bar, which
    // the screenshot check looks for.
    function overflows() {
        var root = document.documentElement;
        var stageHeight = STAGE_MIN_HEIGHT + extraHeight();
        if (root.scrollWidth > STAGE_WIDTH || root.scrollHeight > Math.max(stageHeight, window.innerHeight)) {
            return true;
        }
        var stage = byId('stage');
        if (stage.scrollWidth > stage.clientWidth || stage.scrollHeight > stage.clientHeight) {
            return true;
        }
        var elements = stage.querySelectorAll('*');
        for (var i = 0; i < elements.length; i++) {
            var element = elements[i];
            if (element.id === 'overflow-bar' || element.closest('svg') || element.closest('[hidden]')) {
                continue;
            }
            if (element.scrollWidth > element.clientWidth && element.clientWidth > 0) {
                return true;
            }
            var box = element.getBoundingClientRect();
            if (box.width > 0 && (box.left < 0 || box.top < 0 || box.right > STAGE_WIDTH || box.bottom > stageHeight)) {
                return true;
            }
        }
        // The Pi status grows rightwards and must stay clear of its divider.
        if (!byId('pi-band').hidden && byId('pi-status').getBoundingClientRect().right >
            byId('pi-divider-0').getBoundingClientRect().left - 12) {
            return true;
        }
        // The header cluster grows leftwards and must stay clear of the title.
        return byId('cluster').getBoundingClientRect().left <
            byId('title').getBoundingClientRect().right + 24;
    }

    // ---- start ------------------------------------------------------------

    if (debug) {
        var debugLine = byId('footer-debug');
        debugLine.hidden = false;
        var showViewport = function () {
            debugLine.textContent = window.innerWidth + ' \u00d7 ' + window.innerHeight +
                ' @ ' + window.devicePixelRatio;
        };
        showViewport();
        window.addEventListener('resize', showViewport);
    }

    if (fixtureName !== null) {
        byId('footer-right').hidden = false;
        if (fixtureName === 'unreachable') {
            loadFixture('normal');
            forcedUnreachable = true;
            frozenElapsedMs = UNREACHABLE_FIXTURE_AGE_MS;
        } else {
            loadFixture(fixtureName);
            frozenElapsedMs = 0;
        }
        render();
        byId('overflow-bar').hidden = !overflows();
    } else {
        render();
        poll();
        // The plot is drawn for the stage height; follow it at once.
        window.addEventListener('resize', render);
        // Independent of fetch, so a hung request cannot freeze a live look.
        setInterval(render, 1000);
    }
}());
