import { t } from '../i18n';
import React, { useId, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';

type Option = { value: string; label: React.ReactNode; disabled?: boolean };
type Props = Pick<React.InputHTMLAttributes<HTMLInputElement>,
  'id' | 'className' | 'disabled' | 'required' | 'placeholder' | 'inputMode' | 'aria-label' | 'aria-labelledby' | 'aria-describedby'> & {
  value: string;
  inline?: boolean;
  onValueChange(value: string): void;
} & ({ children: React.ReactNode; suggestions?: never } | { suggestions: string[]; children?: never });

export default function Dropdown({ children, suggestions, value, onValueChange, className = 'input',
  required, placeholder, inline = false, ...attributes }: Props) {
  const editable = suggestions !== undefined;
  const [filterSuggestions, setFilterSuggestions] = useState(false);
  const options: Option[] = editable
    ? suggestions.filter((item) => !filterSuggestions || item.toLowerCase().includes(value.toLowerCase()))
      .map((item) => ({ value: item, label: item }))
    : React.Children.toArray(children).filter(React.isValidElement<React.OptionHTMLAttributes<HTMLOptionElement>>).map(({ props }) => ({
      value: String(props.value ?? ''), label: props.children, disabled: props.disabled,
    }));
  const selected = options.findIndex((option) => option.value === value);
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(-1);
  const anchor = useRef<HTMLSpanElement>(null);
  const control = useRef<HTMLInputElement | HTMLButtonElement | null>(null);
  const popup = useRef<HTMLSpanElement>(null);
  const listId = useId();
  const host = open && anchor.current?.closest('.expiry-calendar, dialog[open]') || document.body;
  const expanded = open && options.length > 0 && !attributes.disabled;

  useLayoutEffect(() => {
    const field = anchor.current;
    const list = popup.current;
    if (!expanded || !field || !list) return;

    const place = () => {
      const rect = field.getBoundingClientRect();
      const gap = 4;
      const width = Math.min(Math.max(rect.width, 112), window.innerWidth - 16);
      list.style.left = Math.max(8, Math.min(rect.left, window.innerWidth - width - 8)) + 'px';
      list.style.top = rect.bottom + gap + 'px';
      list.style.width = width + 'px';
      list.style.maxHeight = Math.max(0, Math.min(240, window.innerHeight - rect.bottom - gap - 8)) + 'px';
    };

    const dismissOutside = (event: PointerEvent) => {
      const target = event.target as Node;
      if (!field.contains(target) && !list.contains(target)) setOpen(false);
    };

    document.addEventListener('pointerdown', dismissOutside);
    if (inline) {
      list.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    } else {
      if (window.innerHeight - field.getBoundingClientRect().bottom < 80) {
        field.scrollIntoView({ block: 'center', inline: 'nearest' });
      }
      place();
      window.addEventListener('scroll', place, true);
      window.addEventListener('resize', place);
    }
    return () => {
      document.removeEventListener('pointerdown', dismissOutside);
      window.removeEventListener('scroll', place, true);
      window.removeEventListener('resize', place);
    };
  }, [expanded, host, inline]);

  useLayoutEffect(() => {
    if (expanded && active >= 0) {
      const list = popup.current;
      const option = list?.children[active] as HTMLElement | undefined;
      if (!list || !option) return;
      if (option.offsetTop < list.scrollTop) list.scrollTop = option.offsetTop;
      const bottom = option.offsetTop + option.offsetHeight;
      if (bottom > list.scrollTop + list.clientHeight) list.scrollTop = bottom - list.clientHeight;
    }
  }, [expanded, active]);

  function toggle() {
    setFilterSuggestions(false);
    control.current?.focus({ preventScroll: true });
    setOpen(!open);
    setActive(editable ? -1 : selected);
  }

  function choose(index: number) {
    const option = options[index];
    if (!option || option.disabled) return;
    onValueChange(option.value);
    setOpen(false);
    control.current?.focus({ preventScroll: true });
  }

  function handleKey(event: React.KeyboardEvent) {
    const key = event.key;
    if (expanded && key === 'Escape') {
      event.preventDefault();
      event.stopPropagation();
      setOpen(false);
      return;
    }
    if (expanded && key === 'Enter' && (!editable || active >= 0)) {
      event.preventDefault();
      choose(active);
      return;
    }
    if (expanded && !editable && key === ' ') {
      event.preventDefault();
      choose(active);
      return;
    }
    if (key === 'ArrowDown' || key === 'ArrowUp' || (!editable && expanded && (key === 'Home' || key === 'End'))) {
      if (!options.length) return;
      event.preventDefault();
      const direction = key === 'ArrowUp' || key === 'End' ? -1 : 1;
      const edge = direction === 1 ? 0 : options.length - 1;
      const start = key === 'Home' || key === 'End' || active < 0 || !expanded ? edge : active + direction;
      if (!expanded) setOpen(true);
      for (let i = start; i >= 0 && i < options.length; i += direction) {
        if (!options[i].disabled) {
          setActive(i);
          break;
        }
      }
    }
  }

  const combobox = {
    ...attributes,
    role: 'combobox',
    'aria-haspopup': 'listbox' as const,
    'aria-expanded': expanded,
    'aria-controls': expanded ? listId : undefined,
    'aria-activedescendant': expanded && options[active] ? listId + '-' + active : undefined,
    'aria-required': required,
    onKeyDown: handleKey,
    onBlur: () => setOpen(false),
  };

  const listbox = expanded && (
    <span className={inline ? 'dropdown-options dropdown-options-inline' : 'dropdown-options'} ref={popup} id={listId} role="listbox"
      aria-label={attributes['aria-label'] || t("可选项")} aria-labelledby={attributes['aria-labelledby']}
      onMouseDown={(event) => event.preventDefault()}
      onClick={(event) => { if (inline) event.preventDefault(); }}>
      {options.map((option, index) => (
        <span key={index} id={listId + '-' + index} role="option"
          aria-selected={selected === index} aria-disabled={option.disabled || undefined}
          data-active={active === index || undefined} onClick={() => choose(index)}>
          <span>{option.label}</span>
          {selected === index && <span aria-hidden="true">✓</span>}
        </span>
      ))}
    </span>
  );

  return (
    <span className="dropdown" ref={anchor}>
      <span className="dropdown-field">
        {editable ? (
          <input {...combobox} className={className + ' dropdown-control'} value={value} placeholder={placeholder}
            autoComplete="off" aria-autocomplete="list" ref={(node) => { control.current = node; }}
            onChange={(event) => {
              onValueChange(event.target.value);
              setActive(-1);
              setFilterSuggestions(true);
              setOpen(true);
            }} />
        ) : (
          <button {...combobox} className={className + ' dropdown-control'} type="button"
            ref={(node) => { control.current = node; }} onClick={toggle}>
            <span>{options[selected]?.label ?? options[0]?.label ?? placeholder}</span>
          </button>
        )}
        {editable && options.length > 0 && (
          <button className="dropdown-toggle" type="button" tabIndex={-1} disabled={attributes.disabled}
            aria-label={t("显示选项")} aria-expanded={expanded}
            onMouseDown={(event) => event.preventDefault()} onClick={toggle}>
            <span className="dropdown-arrow" aria-hidden="true" />
          </button>
        )}
        {!editable && <span className="dropdown-arrow dropdown-indicator" aria-hidden="true" />}
        {!editable && required && (
          <select className="dropdown-validation" value={value} required disabled={attributes.disabled}
            tabIndex={-1} aria-hidden="true" onChange={() => {}}
            onInvalid={(event) => {
              event.preventDefault();
              control.current?.focus();
              setActive(selected);
              setOpen(true);
            }}>{children}</select>
        )}
      </span>
      {inline ? listbox : listbox && createPortal(listbox, host)}
    </span>
  );
}
