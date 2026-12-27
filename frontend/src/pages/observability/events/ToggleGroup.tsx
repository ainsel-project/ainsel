type ToggleGroupProps<T extends string> = {
  label: string
  options: { value: T; label: string }[]
  /** Undefined when the current state matches none of the options. */
  value: T | undefined
  onChange: (next: T) => void
}

/** A one-of-many view switch, drawn like the observability range selector. */
export function ToggleGroup<T extends string>({
  label,
  options,
  value,
  onChange,
}: ToggleGroupProps<T>) {
  return (
    <div className="range-selector" role="group" aria-label={label}>
      {options.map((o) => (
        <button
          key={o.value}
          type="button"
          className={o.value === value ? 'active' : ''}
          aria-pressed={o.value === value}
          onClick={() => onChange(o.value)}
        >
          {o.label}
        </button>
      ))}
    </div>
  )
}
