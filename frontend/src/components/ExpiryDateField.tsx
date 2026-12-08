import { currentLanguage, t } from '../i18n';
import React, { useLayoutEffect, useRef, useState } from 'react';
import { DayPicker, useDayPicker } from 'react-day-picker';
import type { DropdownProps } from 'react-day-picker';
import 'react-day-picker/style.css';
import Dropdown from './Dropdown';

const WEEKDAYS = ['日', '一', '二', '三', '四', '五', '六'];
const monthLabel = (date: Date) => currentLanguage() === 'zh-CN'
  ? (date.getMonth() + 1) + '月' : date.toLocaleDateString('en', { month: 'long' });
const yearLabel = (date: Date) => currentLanguage() === 'zh-CN' ? date.getFullYear() + '年' : String(date.getFullYear());

function calendarDropdown(unit: 'month' | 'year') {
  return function CalendarDropdown({ value, disabled, options, 'aria-label': label }: DropdownProps) {
    const { months, goToMonth } = useDayPicker();
    return (
      <Dropdown aria-label={label} disabled={disabled} value={String(value)} onValueChange={(next) => {
        const date = new Date(months[0].date);
        if (unit === 'month') date.setMonth(Number(next));
        else date.setFullYear(Number(next));
        goToMonth(date);
      }}>
        {options?.map((option) => (
          <option key={option.value} value={String(option.value)} disabled={option.disabled}>{option.label}</option>
        ))}
      </Dropdown>
    );
  };
}

const calendarDropdowns = { MonthsDropdown: calendarDropdown('month'), YearsDropdown: calendarDropdown('year') };

function formatDate(date: Date) {
  const year = String(date.getFullYear()).padStart(4, '0');
  const month = String(date.getMonth() + 1).padStart(2, '0');
  const day = String(date.getDate()).padStart(2, '0');
  return [year, month, day].join('-');
}

export function normalizeExpiryDate(value: string): string | undefined {
  const input = value.trim().normalize('NFKC');
  if (!input) return '';
  const separated = input.replace(/^(\d{4})(\d{2})(\d{2})$/, '$1-$2-$3')
    .replace(/^(\d{4})年\s*(\d{1,2})月\s*(\d{1,2})日$/, '$1-$2-$3');
  const parts = /^(\d{4})([-/.])(\d{1,2})\2(\d{1,2})$/.exec(separated);
  if (!parts) return;
  const [, year, , month, day] = parts;
  if (year === '0000') return;
  const formatted = `${year}-${month.padStart(2, '0')}-${day.padStart(2, '0')}`;
  const date = new Date(formatted + 'T12:00:00');
  if (!Number.isNaN(date.getTime()) && formatDate(date) === formatted) return formatted;
}

export default function ExpiryDateField({ value, onChange }: {
  value: string;
  onChange(value: string): void;
}) {
  const [open, setOpen] = useState(false);
  const field = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const calendar = useRef<HTMLDivElement>(null);
  const normalized = normalizeExpiryDate(value);
  const selected = normalized ? new Date(normalized + 'T12:00:00') : undefined;
  const currentYear = new Date().getFullYear();
  const startMonth = new Date(1900, 0);
  if (selected && selected < startMonth) startMonth.setFullYear(selected.getFullYear());

  useLayoutEffect(() => {
    const anchor = field.current;
    const popup = calendar.current;
    if (!open || !anchor || !popup) return;
    const margin = 8;
    const placeCalendar = () => {
      const { left, top, bottom } = anchor.getBoundingClientRect();
      const { offsetWidth: width, offsetHeight: height } = popup;
      const fitsBelow = bottom + margin + height <= window.innerHeight - margin;
      const preferredTop = fitsBelow ? bottom + margin : top - margin - height;
      popup.style.top = Math.max(margin, Math.min(preferredTop, window.innerHeight - height - margin)) + 'px';
      popup.style.left = Math.max(margin, Math.min(left, window.innerWidth - width - margin)) + 'px';
    };
    const dismissOutside = (event: PointerEvent) => {
      if (!anchor.contains(event.target as Node)) setOpen(false);
    };
    placeCalendar();
    window.addEventListener('resize', placeCalendar);
    window.addEventListener('scroll', placeCalendar, true);
    document.addEventListener('pointerdown', dismissOutside);
    return () => {
      window.removeEventListener('resize', placeCalendar);
      window.removeEventListener('scroll', placeCalendar, true);
      document.removeEventListener('pointerdown', dismissOutside);
    };
  }, [open]);

  const close = () => {
    setOpen(false);
    trigger.current?.focus({ preventScroll: true });
  };

  const choose = (date?: Date) => {
    onChange(date ? formatDate(date) : '');
    close();
  };

  return (
    <div className="field">
      <label className="field-label" htmlFor="server-expiry-date">{t("到期日期")}</label>
      <div className="expiry-date-field" ref={field}
        onKeyDown={(event) => {
          if (open && event.key === 'Tab') {
            window.requestAnimationFrame(() => {
              if (!field.current?.contains(document.activeElement)) setOpen(false);
            });
          }
          if (open && event.key === 'Escape') {
            event.preventDefault();
            event.stopPropagation();
            close();
          }
        }}>
        <input id="server-expiry-date" className="input" type="text" value={value}
          placeholder={t("如 20271208")} inputMode="numeric" autoComplete="off" spellCheck={false}
          onBlur={() => {
            if (normalized !== undefined && normalized !== value) onChange(normalized);
          }}
          onChange={(event) => onChange(event.target.value)} />
        <button ref={trigger} type="button" className="btn btn-ghost btn-sm" aria-expanded={open}
          aria-haspopup="dialog" aria-controls={open ? 'server-expiry-calendar' : undefined}
          aria-label={t("选择到期日期")} onClick={() => setOpen(!open)}>{t("日历")}</button>
        {open && (
          <div className="expiry-calendar" ref={calendar} id="server-expiry-calendar"
            role="dialog" aria-label={t("选择到期日期")}>
            <DayPicker mode="single" required selected={selected} defaultMonth={selected}
              onSelect={choose} autoFocus fixedWeeks showOutsideDays
              weekStartsOn={0} captionLayout="dropdown" navLayout="after" components={calendarDropdowns}
              startMonth={startMonth}
              endMonth={new Date(Math.max(currentYear + 30, selected?.getFullYear() ?? currentYear), 11)}
              formatters={{
                formatMonthDropdown: monthLabel, formatYearDropdown: yearLabel,
                formatWeekdayName: (date) => t(WEEKDAYS[date.getDay()]),
              }}
              labels={{
                labelNav: () => t("切换月份"),
                labelPrevious: () => t("上个月"), labelNext: () => t("下个月"),
                labelMonthDropdown: () => t("月份"), labelYearDropdown: () => t("年份"),
                labelGrid: (date) => date.toLocaleDateString(currentLanguage(), { month: 'long', year: 'numeric' }),
                labelWeekday: (date) => date.toLocaleDateString(currentLanguage(), { weekday: 'long' }),
                labelDayButton: (date, modifiers) => {
                  const status = modifiers.selected ? t("，已选中") : modifiers.today ? t("，今天") : '';
                  return formatDate(date) + status;
                },
              }} />
            <div className="expiry-calendar-actions">
              <button type="button" className="btn btn-ghost btn-sm" onClick={() => choose()}>{t("清空")}</button>
              <button type="button" className="btn btn-ghost btn-sm" onClick={() => choose(new Date())}>{t("今天")}</button>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
