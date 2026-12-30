import type { FocusEventHandler } from 'react'

type Option = {
  value: string
  label: string
  disabled?: boolean
}

type SelectProps = {
  id?: string
  value: string
  onChange: (next: string) => void
  options: readonly Option[]
  emptyLabel?: string
  size?: 'md' | 'sm'
  disabled?: boolean
  className?: string
  'aria-label'?: string
  onFocus?: FocusEventHandler<HTMLSelectElement>
  onBlur?: FocusEventHandler<HTMLSelectElement>
}

export function Select({
  id,
  value,
  onChange,
  options,
  emptyLabel,
  size = 'md',
  disabled,
  className,
  onFocus,
  onBlur,
  ...rest
}: SelectProps) {
  const cls = ['select', size === 'sm' && 'sm', className].filter(Boolean).join(' ')
  return (
    <select
      id={id}
      className={cls}
      value={value}
      disabled={disabled}
      onChange={(e) => onChange(e.target.value)}
      aria-label={rest['aria-label']}
      onFocus={onFocus}
      onBlur={onBlur}
    >
      {emptyLabel !== undefined ? <option value="">{emptyLabel}</option> : null}
      {options.map((opt) => (
        <option key={opt.value} value={opt.value} disabled={opt.disabled}>
          {opt.label}
        </option>
      ))}
    </select>
  )
}
