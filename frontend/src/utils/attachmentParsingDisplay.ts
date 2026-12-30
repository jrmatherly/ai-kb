import type { ComposerTranslation } from 'vue-i18n'
import { escapeHTML } from './security.ts'

type AttachmentParsingEvent = {
  success?: boolean
  output?: string
  error?: string
  tool_data?: Record<string, unknown> | null
}

export function resolveAttachmentParsingCounts(event: AttachmentParsingEvent): {
  parsed: number
  skipped: number
} {
  const toolData = event.tool_data
  if (toolData && toolData.parsed_count !== undefined) {
    return {
      parsed: Number(toolData.parsed_count) || 0,
      skipped: Number(toolData.skipped_count) || 0,
    }
  }

  return parseAttachmentOutput(event.output)
}

function parseAttachmentOutput(output?: string): { parsed: number; skipped: number } {
  if (!output) return { parsed: 0, skipped: 0 }

  // Matches the attachment_parsing summary built in internal/handler/session/qa.go.
  const parsedMatch = output.match(/Parsed\s*(\d+)\s*attachment/i)
  const skippedMatch = output.match(/(\d+)\s*skipped/i)

  return {
    parsed: Number(parsedMatch?.[1] ?? 0) || 0,
    skipped: Number(skippedMatch?.[1] ?? 0) || 0,
  }
}

/** Read and total page counts of the turn's scans that the OCR page limit cut off, or null. */
export function getUnreadScanPages(event: AttachmentParsingEvent): { read: number; total: number } | null {
  const read = Number(event.tool_data?.ocr_pages_read) || 0
  const total = Number(event.tool_data?.ocr_pages_total) || 0
  return total > read ? { read, total } : null
}

export function getAttachmentParsingSummaryHtml(
  t: ComposerTranslation,
  event: AttachmentParsingEvent,
): string {
  if (event.success === false) {
    const err = String(event.error || event.output || '').trim()
    if (!err) return ''
    const normalized = err.replace(/^Attachment parsing failed:\s*/i, '').trim()
    return escapeHTML(normalized || err)
  }

  const summary = getParsedCountHtml(t, event)
  const pages = getUnreadScanPages(event)
  if (!pages) return summary
  return `${summary}<br>${t('agentStream.attachmentParsing.pagesUnread', {
    read: `<strong>${pages.read}</strong>`,
    total: `<strong>${pages.total}</strong>`,
  })}`
}

function getParsedCountHtml(t: ComposerTranslation, event: AttachmentParsingEvent): string {
  const { parsed, skipped } = resolveAttachmentParsingCounts(event)
  if (parsed === 0 && skipped === 0) {
    return t('agentStream.attachmentParsing.noneReady')
  }
  if (skipped > 0) {
    return t('agentStream.attachmentParsing.parsedWithSkipped', {
      parsed: `<strong>${parsed}</strong>`,
      skipped: `<strong>${skipped}</strong>`,
    })
  }
  return t('agentStream.attachmentParsing.parsedSummary', {
    count: `<strong>${parsed}</strong>`,
  })
}
