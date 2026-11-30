import { useEffect, useState } from 'react'

/**
 * Theme is applied via a `light` class on <html> that remaps the neutral
 * color ramp (see index.css). The class is set pre-render in main.tsx from
 * localStorage / prefers-color-scheme, so this component only flips it.
 */
export type Theme = 'system' | 'light' | 'dark'

const KEY = 'orbit-theme'

export function initialTheme(): Theme {
  const saved = localStorage.getItem(KEY)
  return saved === 'light' || saved === 'dark' ? saved : 'system'
}

export function applyTheme(theme: Theme) {
  const root = document.documentElement
  const prefersLight = window.matchMedia('(prefers-color-scheme: light)').matches
  root.classList.toggle('light', theme === 'light' || (theme === 'system' && prefersLight))
}

export function ThemeToggle() {
  const [theme, setTheme] = useState<Theme>(() => initialTheme())

  // Follow the OS while in system mode.
  useEffect(() => {
    const mq = window.matchMedia('(prefers-color-scheme: light)')
    const onChange = () => {
      if (initialTheme() === 'system') applyTheme('system')
    }
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [])

  function cycle() {
    const next: Theme = theme === 'system' ? 'light' : theme === 'light' ? 'dark' : 'system'
    setTheme(next)
    localStorage.setItem(KEY, next)
    applyTheme(next)
  }

  const label =
    theme === 'system' ? 'System theme' : theme === 'light' ? 'Light theme' : 'Dark theme'
  const icon =
    theme === 'system' ? (
      // Half circle: follows the OS
      <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
        <circle cx="12" cy="12" r="9" />
        <path d="M12 3a9 9 0 0 0 0 18" fill="currentColor" />
      </svg>
    ) : theme === 'light' ? (
      <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
        <circle cx="12" cy="12" r="4" />
        <path d="M12 2v2m0 16v2M4.9 4.9l1.4 1.4m11.4 11.4 1.4 1.4M2 12h2m16 0h2M4.9 19.1l1.4-1.4m11.4-11.4 1.4-1.4" />
      </svg>
    ) : (
      <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
        <path d="M21 12.8A9 9 0 1 1 11.2 3a7 7 0 0 0 9.8 9.8Z" />
      </svg>
    )

  return (
    <button
      onClick={cycle}
      title={label}
      aria-label={label}
      className="flex items-center gap-1.5 rounded px-2 py-1.5 text-left text-neutral-500 hover:bg-neutral-900 hover:text-neutral-100"
    >
      {icon}
      <span className="text-xs">{label}</span>
    </button>
  )
}
