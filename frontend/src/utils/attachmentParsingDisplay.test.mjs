import assert from 'node:assert/strict'
import test from 'node:test'

import {
  getAttachmentParsingSummaryHtml,
  getUnreadScanPages,
  resolveAttachmentParsingCounts,
} from './attachmentParsingDisplay.ts'

const t = (key, params) => {
  if (key === 'agentStream.attachmentParsing.parsedSummary') {
    return `Parsed ${params?.count} attachment(s)`
  }
  if (key === 'agentStream.attachmentParsing.parsedWithSkipped') {
    return `Parsed ${params?.parsed} attachment(s), ${params?.skipped} skipped (still processing)`
  }
  if (key === 'agentStream.attachmentParsing.noneReady') {
    return 'No parsed attachments available'
  }
  if (key === 'agentStream.attachmentParsing.pagesUnread') {
    return `Read only ${params?.read} of ${params?.total} scanned pages`
  }
  if (key === 'agentStream.attachmentParsing.pagesOcrOff') {
    return `Scanned pages not read: ${params?.count}`
  }
  return key
}

test('resolveAttachmentParsingCounts prefers structured tool_data', () => {
  assert.deepEqual(
    resolveAttachmentParsingCounts({
      tool_data: { parsed_count: 2, skipped_count: 1 },
    }),
    { parsed: 2, skipped: 1 },
  )
})

test('resolveAttachmentParsingCounts falls back to the output text', () => {
  assert.deepEqual(
    resolveAttachmentParsingCounts({
      output: 'Parsed 3 attachment(s), 1 skipped (still processing)',
    }),
    { parsed: 3, skipped: 1 },
  )
})

test('getAttachmentParsingSummaryHtml renders parsed count', () => {
  const html = getAttachmentParsingSummaryHtml(t, {
    success: true,
    tool_data: { parsed_count: 1, skipped_count: 0 },
  })
  assert.equal(html, 'Parsed <strong>1</strong> attachment(s)')
})

test('getAttachmentParsingSummaryHtml renders skipped count', () => {
  const html = getAttachmentParsingSummaryHtml(t, {
    success: true,
    tool_data: { parsed_count: 2, skipped_count: 1 },
  })
  assert.equal(html, 'Parsed <strong>2</strong> attachment(s), <strong>1</strong> skipped (still processing)')
})

test('getAttachmentParsingSummaryHtml says which scanned pages were left out', () => {
  const event = { success: true, tool_data: { parsed_count: 1, ocr_pages_read: 8, ocr_pages_total: 20 } }
  assert.equal(
    getAttachmentParsingSummaryHtml(t, event),
    'Parsed <strong>1</strong> attachment(s)<br>Read only <strong>8</strong> of <strong>20</strong> scanned pages',
  )
  assert.deepEqual(getUnreadScanPages(event), { read: 8, total: 20, ocrOff: 0 })
  assert.equal(getUnreadScanPages({ tool_data: { parsed_count: 1 } }), null)
})

test('getAttachmentParsingSummaryHtml says which pages were skipped because scanned OCR was off', () => {
  const event = { success: true, tool_data: { parsed_count: 1, ocr_off_pages: 3 } }
  assert.equal(
    getAttachmentParsingSummaryHtml(t, event),
    'Parsed <strong>1</strong> attachment(s)<br>Scanned pages not read: <strong>3</strong>',
  )
  assert.deepEqual(getUnreadScanPages(event), { read: 0, total: 0, ocrOff: 3 })
  const both = { success: true, tool_data: { parsed_count: 2, ocr_pages_read: 8, ocr_pages_total: 20, ocr_off_pages: 3 } }
  assert.match(getAttachmentParsingSummaryHtml(t, both), /<br>Read only .*<br>Scanned pages not read/)
})

test('getAttachmentParsingSummaryHtml escapes the file name in an error', () => {
  const html = getAttachmentParsingSummaryHtml(t, {
    success: false,
    error: 'Attachment parsing failed: attachment <img src=x onerror=alert(1)>.pdf failed to parse',
  })
  assert.ok(html.startsWith('attachment &lt;img src'), html)
  assert.ok(!html.includes('<'), html)
})
