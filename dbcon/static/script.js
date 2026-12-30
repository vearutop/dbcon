/**
 * @typedef Result
 * @type {Object}
 * @property {String} statement - SQL Statement.
 * @property {String} error - Error message.
 * @property {String} instance - DB instance name.
 * @property {String} elapsed - Time spent for a query.
 * @property {Array<String>} columns - List of columns.
 * @property {Array<Array<*>>} values - Data.
 * @property {Object} histogram - Histogram presentation options, when present.
 */

/**
 * @param {Result} result
 * @param {Number} idx
 */
function renderResult(result, idx) {
    var desc = result.statement
    var res = ""

    // Header.
    if (desc.includes("-- #")) {
        let h = desc.match(/-- #(.+)/)
        if (h && h[1]) {
            res += '<h2>' + h[1].trim() + '</h2>'
        }
    }

    // Description.
    if (desc.includes("-- >")) {
        var b = ""
        let d = desc.matchAll(/-- >(.+)/g)
        for (var l of d) {
            if (l[1].trim()) {
                b += '<p>' + l[1].trim() + '</p>'
            }
        }

        if (b) {
            res += b
        }
    }

    var strip = desc.includes("-- strip")

    if (!strip) {
        res += '<pre>' + escapeHTML(result.statement) + '</pre>'
    }

    if (result.truncated) {
        res += '<p class="alert alert-warning">' + $('<div>').text(result.truncated).html() + '</p>'
    }

    if (result.error) {
        res += '<p><a class="ai btn btn-info" onclick="return fixStatementAI(' + idx + ')">Fix 🤖</a> <code>' + escapeHTML(result.error) + '</code></p>';

        $('#query-results').append('<div>' + res + '</div>')

        return
    }

    let plotOpts = plotDirectiveOpts(result.statement)

    // A pie needs at least 2 rows to mean anything; fall back to a table otherwise.
    if (plotOpts && plotOpts.kind === 'pie' && (!result.values || result.values.length <= 1)) {
        plotOpts = null
    }

    var rowsCnt = 0
    if (result.values && !strip) {
        res += '<a href="#" onclick="return downloadCSV(' + idx + ')" style="margin-bottom: 10px" class="btn btn-info">Download CSV</a> '

        // Only a table can be copied as a table, not a plot.
        if (!plotOpts && result.columns && result.columns.length && result.values.length) {
            res += '<a href="#" onclick="return copyTable(this)" style="margin-bottom: 10px" class="btn btn-info">Copy</a> ' +
                '<a href="#" onclick="return copyTable(this, true)" style="margin-bottom: 10px" class="btn btn-info">Copy as Markdown</a> '
        }

        rowsCnt = result.values.length
    }
    if (!strip) {
        res += '<span>Rows: ' + rowsCnt + ', elapsed: ' + result.elapsed + '</span>\n'
    }

    if (result.histogram) {
        res += renderHistogramPercentiles(result.histogram, plotOpts && plotOpts.value && plotOpts.value.unit === 's' ? formatSeconds : Number)
    }

    if (plotOpts && result.histogram && result.histogram.heatmap) {
        let containerId = 'heatmap-' + idx
        plotOpts.kind = 'heatmap'
        plotOpts.heatmap = {percent: !!result.histogram.percent}
        if (!result.histogram.x_numeric) {
            plotOpts.x = {...plotOpts.x, type: 'category'}
        }
        res += '<div id="' + containerId + '"></div>' +
            '<script>Plot.draw(' + scriptJSON(containerId) + ', ' +
            scriptJSON(result) + ', ' + scriptJSON(plotOpts) + ')<\/script>'
    } else if (plotOpts && result.histogram) {
        let containerId = 'histogram-' + idx
        plotOpts.kind = 'histogram'
        plotOpts.histogram = {percent: !!result.histogram.percent}
        plotOpts.value = {...plotOpts.value, label: result.histogram.value}
        // Keep the closing script tag escaped for portable HTML reports.
        res += '<div id="' + containerId + '"></div>' +
            '<script>Plot.draw(' + scriptJSON(containerId) + ', ' +
            scriptJSON(result) + ', ' + scriptJSON(plotOpts) + ')<\/script>'
    } else if (plotOpts) {
        let containerId = (plotOpts.kind === 'pie' ? 'pie-' : 'plot-') + idx

        // The closing script tag below has an escaped slash: this source file's own text
        // gets bundled verbatim into one big inline script block by the portable report
        // (see downloadHTMLReport in script_extra.js), and an unescaped closing tag would
        // make the HTML parser end that block early, right here, breaking the whole report.
        res += '<div id="' + containerId + '"></div>' +
            '<script>Plot.draw(' + scriptJSON(containerId) + ', ' +
            scriptJSON({columns: result.columns, values: result.values}) + ', ' +
            scriptJSON(plotOpts) + ')<\/script>'
    } else if (!result.columns || !result.columns.length) {
        // Nothing to tabulate (comments only, DDL), keep the separator without an empty table.
        res += '<hr/>'
    } else if (!result.values || !result.values.length) {
        res += '<p><em>no data</em></p><hr/>'
    } else {
        let transpose = result.statement.includes("-- transpose")

        if (transpose) {
            res += renderTransposedTable(result, result.statement.includes("-- transpose:skip_similar"))
        } else {
            res += renderTable(result)
        }
    }

    $('#query-results').append('<div>' + res + '</div>')
}

/**
 * Downloads the result as CSV, straight from the data already shown, without querying again.
 * @param {Number} idx
 */
function downloadCSV(idx) {
    const result = results[idx]
    const cell = v => {
        if (v === null || v === undefined) return ''
        const s = typeof v === 'string' ? v : JSON.stringify(v)

        return /[",\r\n]/.test(s) ? '"' + s.replace(/"/g, '""') + '"' : s
    }

    const lines = [result.columns.map(cell).join(',')]
    for (const row of result.values || []) {
        lines.push(row.map(cell).join(','))
    }

    const name = askFileName('result-' + (Number(idx) + 1), '.csv')
    if (name) {
        download_file(name, lines.join('\n') + '\n', 'text/csv')
    }

    return false
}

/**
 * Exports the table next to the button as it is shown (current sorting and search filter),
 * without the search row and sorting links.
 * @param {Element} btn
 * @returns {{html: string, tsv: string, md: string}}
 */
function tableExport(btn) {
    const table = btn.closest('div').querySelector('table.result')
    const head = [...table.querySelectorAll('thead tr:first-child th')].map(th => th.textContent.trim())
    const rows = [...table.querySelectorAll('tbody tr')]
        .filter(tr => tr.style.display !== 'none')
        .map(tr => [...tr.children])

    const esc = s => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    const flat = s => s.replace(/\s*[\t\r\n]+\s*/g, ' ').trim()
    const md = s => s.trim().replace(/\|/g, '\\|').replace(/\r?\n/g, '<br>')

    return {
        html: '<table><thead><tr>' + head.map(h => '<th>' + esc(h) + '</th>').join('') + '</tr></thead><tbody>' +
            rows.map(r => '<tr>' + r.map(td => '<td>' + td.innerHTML + '</td>').join('') + '</tr>').join('') +
            '</tbody></table>',
        tsv: [head].concat(rows.map(r => r.map(td => td.textContent))).map(r => r.map(flat).join('\t')).join('\n') + '\n',
        md: '| ' + head.map(md).join(' | ') + ' |\n| ' + head.map(() => '---').join(' | ') + ' |\n' +
            rows.map(r => '| ' + r.map(td => md(td.textContent)).join(' | ') + ' |\n').join(''),
    }
}

/**
 * Copies the table to clipboard: as a rich table with TSV fallback (pastes into spreadsheets and documents),
 * or as Markdown text.
 * @param {Element} btn
 * @param {Boolean} markdown
 */
function copyTable(btn, markdown) {
    const t = tableExport(btn)
    const data = markdown ? {'text/plain': t.md} : {'text/html': t.html, 'text/plain': t.tsv}

    // The copy event works without secure context, unlike navigator.clipboard.
    const onCopy = e => {
        for (const type in data) e.clipboardData.setData(type, data[type])
        e.preventDefault()
    }
    document.addEventListener('copy', onCopy)
    const ta = document.createElement('textarea')
    document.body.appendChild(ta)
    ta.select()
    const ok = document.execCommand('copy')
    ta.remove()
    document.removeEventListener('copy', onCopy)

    const label = btn.textContent
    btn.textContent = ok ? 'Copied ✓' : 'Copy failed'
    setTimeout(() => btn.textContent = label, 1500)

    return false
}

/**
 * Asks for the name of a file to download, adding the extension if it is missing.
 * @param {String} def name without extension
 * @param {String} ext extension with the dot
 * @returns {?String} null if cancelled
 */
function askFileName(def, ext) {
    const name = (prompt('File name:', def + ext) || '').trim()
    if (!name) {
        return null
    }

    return name.toLowerCase().endsWith(ext) ? name : name + ext
}

function download_file(name, contents, mime_type) {
    const dlink = document.createElement('a')
    dlink.download = name
    dlink.href = window.URL.createObjectURL(new Blob([contents], {type: mime_type || 'text/plain'}))
    dlink.click()

    // revokeObjectURL needs a delay to work properly
    setTimeout(function () {
        window.URL.revokeObjectURL(dlink.href)
    }, 1500)
    dlink.remove()
}

/**
 * Formats seconds like Go's time.Duration, e.g. 1h34m2s, 1.5s, 300ms.
 * @param {number|string} v
 * @returns {string}
 */
function formatSeconds(v) {
    v = Number(v)
    if (!isFinite(v)) return String(v)
    if (v === 0) return '0s'
    const sign = v < 0 ? '-' : ''
    v = Math.abs(v)
    if (v < 1) {
        for (const [unit, mul] of [['ms', 1e3], ['µs', 1e6], ['ns', 1e9]]) {
            if (v * mul >= 1 || unit === 'ns') return sign + parseFloat((v * mul).toFixed(3)) + unit
        }
    }
    const d = Math.floor(v / 86400), h = Math.floor(v % 86400 / 3600), m = Math.floor(v % 3600 / 60)
    const sec = parseFloat((v % 60).toFixed(3))
    return sign + (d ? d + 'd' : '') + (d || h ? h + 'h' : '') + (d || h || m ? m + 'm' : '') + sec + 's'
}

function renderHistogramPercentiles(histogram, fmt) {
    const estimates = histogram.percentiles || []
    if (!estimates.length) return ''

    return '<div class="histogram-percentiles" style="margin:12px 0;display:flex;gap:16px;flex-wrap:wrap">' +
        estimates.map(p => '<span title="Approximate upper bound from collection bucket [' +
            fmt(p.min) + ':' + fmt(p.max) + '], before squashing"><strong>P' +
            Number(p.percent) + '</strong> ≈ ' + fmt(p.value) + '</span>').join('') + '</div>'
}

/**
 * Parses dbcon's `-- plot:*` SQL comment directives into options for Plot.draw (plot-go's Options).
 *
 * Short aliases choose the chart: `-- plot:time` (x.type=time), `-- plot:heatmap`, `-- plot:pie`,
 * `-- plot:stacked_bars`, `-- plot:rows`. Everything else is `-- plot:path=value`, a dotted path into the options,
 * e.g. `-- plot:value.unit=s`, `-- plot:x.format={YYYY}-{MM}`, `-- plot:pie.total=123`;
 * `caption` and `height` are bare keys.
 * @param {String} statement
 * @returns {Object|null}
 */
function plotDirectiveOpts(statement) {
    const directives = [...statement.matchAll(/^[ \t]*--[ \t]*plot(?::(.*))?$/gm)]
    if (!directives.length) {
        return null
    }

    const opts = {kind: 'line'}
    const aliases = {
        time: ['x.type', 'time'],
        heatmap: ['kind', 'heatmap'],
        pie: ['kind', 'pie'],
        stacked_bars: ['stackedBars', true],
        rows: ['rows', true],
    }

    for (const m of directives) {
        const dir = (m[1] || '').trim()
        const eq = dir.indexOf('=')
        const key = (eq < 0 ? dir : dir.slice(0, eq)).trim()
        const value = eq < 0 ? '' : dir.slice(eq + 1).trim()

        if (key in aliases && eq < 0) {
            setPlotOpt(opts, aliases[key][0], aliases[key][1])
        } else if (key === 'caption') {
            opts.caption = value
        } else if (key === 'height') {
            opts.height = parseInt(value, 10) || undefined
        } else if (key.includes('.') && eq >= 0) {
            setPlotOpt(opts, key, /^-?\d+(\.\d+)?$/.test(value) ? parseFloat(value) : value)
        }
    }

    return opts
}

/**
 * Sets a dotted path in opts, creating nested objects.
 * @param {Object} opts
 * @param {String} path
 * @param {*} value
 */
function setPlotOpt(opts, path, value) {
    const keys = path.split('.')
    const last = keys.pop()
    for (const k of keys) {
        if (typeof opts[k] !== 'object' || opts[k] === null) {
            opts[k] = {}
        }
        opts = opts[k]
    }
    opts[last] = value
}

/**
 * @param {Result} result
 * @returns {string}
 */
function renderTable(result) {
    var res = ''

    res += '<table class="pure-table result"><thead><tr>';
    for (k in result.columns) {
        res += '<th>' + escapeHTML(result.columns[k]) + '</th>'
    }
    res += "</tr></thead>\n"

    res += "<tbody>"
    var odd = true
    for (const i in result.values) {
        const item = result.values[i]
        if (odd) {
            res += '<tr class="pure-table-odd">'
            odd = false
        } else {
            res += '<tr>'
            odd = true
        }

        for (const k in item) {
            res += '<td>' + renderValue(item[k]) + '</td>'
        }
        res += '</tr>'
    }
    res += "</tbody></table><hr/>"

    return res
}

/**
 * @param {Result} result
 * @param {Boolean} skipSimilar
 * @returns {string}
 */
function renderTransposedTable(result, skipSimilar) {
    let res = ''

    res += '<table class="pure-table result"><thead><tr>';
    res += '<th>column</th>'

    for (const i in result.values) {
        res += '<th>row '+i+'</th>'
    }

    res += "</tr></thead>\n"

    res += "<tbody>"
    let odd = true
    for (const k in result.columns) {
        if (skipSimilar) {
            let skip = true

            let prev = result.values[0][k]
            for (const i  in result.values) {
                if (i === 0) continue;

                let val = result.values[i][k]

                if (val !== prev) {
                    skip = false

                    break
                }

                prev = val
            }

            if (skip) {
                continue
            }
        }

        if (odd) {
            res += '<tr class="pure-table-odd">'
            odd = false
        } else {
            res += '<tr>'
            odd = true
        }

        res += '<td>' + escapeHTML(result.columns[k]) + '</td>'

        for (const i in result.values) {
            res += '<td>' + renderValue(result.values[i][k]) + '</td>'
        }

        res += '</tr>'
    }
    res += "</tbody></table><hr/>"

    return res
}

function renderValue(v) {
    if (typeof v !== 'string') {
        return v;
    }

    if (v.indexOf("\n") !== -1 || v.indexOf("\t") !== -1) {
        return '<pre>' + escapeHTML(v) + '</pre>';
    }

    return escapeHTML(v);
}

// Query data is text, not markup: unescaped, "&times" in a URL reads as "×" and tags would run.
function escapeHTML(s) {
    return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
}

// JSON that is safe inside an inline <script>: a "</script>" in the data can not close it.
function scriptJSON(v) {
    return JSON.stringify(v).replace(/</g, '\\u003c');
}

/**
 * @type {Array<Result>}
 */
var results = []
var isPortableReport = false;

function renderResults() {
    if (!results) {
        $('#query-results').html("<tr><td>No data.</td></tr>")
        return
    }

    $('#query-results').html('')

    for (var i in results) {
        renderResult(results[i], i)
    }

    if (!$.fn.fancyTable) {
        $.fn.fancyTable = fancyTable
    }

    $('#query-results table.result').fancyTable({
        sortable: true,
        searchable: true,
        fuzzySearch: true,
        pagination: false,
        globalSearch: true
    });
}
