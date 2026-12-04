#!/usr/bin/env python3
"""Render the repository whitepaper with ReportLab; content stays in Markdown."""
import argparse
from html import escape
from pathlib import Path
import re
from reportlab.lib import colors
from reportlab.lib.enums import TA_LEFT
from reportlab.lib.styles import ParagraphStyle, getSampleStyleSheet
from reportlab.lib.pagesizes import A4
from reportlab.platypus import SimpleDocTemplate, Paragraph, Spacer, KeepTogether

ROOT = Path(__file__).resolve().parents[1]


def markup(text):
    value = escape(text)
    value = re.sub(r'`([^`]+)`', r'<font name="Courier">\1</font>', value)
    value = re.sub(r'\*\*([^*]+)\*\*', r'<b>\1</b>', value)
    value = re.sub(r'\*([^*]+)\*', r'<i>\1</i>', value)
    return value.replace('·', '&#183;')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path, default=ROOT / 'output/pdf/constella-whitepaper-draft.pdf')
    args = parser.parse_args()
    args.out.parent.mkdir(parents=True, exist_ok=True)
    styles = getSampleStyleSheet()
    navy = colors.HexColor('#16283b')
    teal = colors.HexColor('#157c89')
    body = ParagraphStyle('PaperBody', fontName='Helvetica', fontSize=10.3, leading=15,
                          textColor=navy, spaceAfter=9, alignment=TA_LEFT)
    heading = ParagraphStyle('PaperHeading', parent=body, fontName='Helvetica-Bold', fontSize=13,
                             leading=17, textColor=teal, spaceBefore=14, spaceAfter=8, keepWithNext=True)
    title = ParagraphStyle('PaperTitle', parent=body, fontName='Helvetica-Bold', fontSize=31, leading=37,
                           textColor=navy, spaceBefore=14, spaceAfter=14, keepWithNext=True)
    subtitle = ParagraphStyle('PaperSubtitle', parent=body, fontSize=15, leading=21, spaceAfter=13, keepWithNext=True)
    small = ParagraphStyle('PaperSmall', parent=body, fontSize=8.6, leading=12, textColor=colors.HexColor('#546679'))
    story = []
    blocks = (ROOT / 'docs/whitepaper.md').read_text().split('\n\n')
    for index, block in enumerate(blocks):
        text = ' '.join(block.strip().splitlines())
        if not text:
            continue
        if text.startswith('# '):
            story.append(Paragraph(markup(text[2:]), title))
        elif text.startswith('## ') and text[3:].startswith('Prime constellation'):
            story.append(Paragraph(markup(text[3:]), subtitle))
        elif text.startswith('## '):
            story.append(Paragraph(markup(text[3:]), heading))
        elif text.startswith('### '):
            story.append(Paragraph(markup(text[4:]), heading))
        elif index < 4:
            story.append(Paragraph(markup(text), small))
            story.append(Spacer(1, 8))
        else:
            # Reference URLs wrap at normal punctuation; avoid long monospaced
            # identifiers that can exceed the text frame.
            if re.match(r'^\d+\. ', text):
                story.append(Paragraph(markup(text), small))
            else:
                story.append(Paragraph(markup(text), body))

    def page(canvas, doc):
        canvas.saveState()
        width, height = A4
        canvas.setStrokeColor(teal)
        canvas.setLineWidth(.6)
        canvas.line(49, height - 37, width - 49, height - 37)
        canvas.setFont('Helvetica', 8)
        canvas.setFillColor(colors.HexColor('#546679'))
        canvas.drawString(49, height - 28, 'CONSTELLA  /  TECHNICAL WHITEPAPER')
        canvas.drawString(49, 29, 'Draft 0.1 - November 20, 2026 - Unaudited prelaunch design')
        canvas.drawRightString(width - 49, 29, str(doc.page))
        canvas.restoreState()

    doc = SimpleDocTemplate(str(args.out), pagesize=A4, rightMargin=49, leftMargin=49,
                            topMargin=55, bottomMargin=49, title='Constella technical whitepaper - Draft 0.1',
                            author='Craig Derington and contributors', pageCompression=1)
    doc.build(story, onFirstPage=page, onLaterPages=page)
    print(args.out)


if __name__ == '__main__':
    main()
