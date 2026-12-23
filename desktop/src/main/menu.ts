// The app menu: macOS's usual items, and Settings…, which Electron's default menu lacks.
// No Electron here, so the shape can be tested; index.ts builds and sets it. updater.ts
// adds "Check for Updates…" after About.
import type { MenuItemConstructorOptions } from 'electron'

export function menuTemplate(name: string, openSettings: () => void): MenuItemConstructorOptions[] {
  return [
    {
      label: name,
      submenu: [
        { role: 'about' },
        { type: 'separator' },
        { label: 'Settings…', accelerator: 'CmdOrCtrl+,', click: openSettings },
        { type: 'separator' },
        { role: 'services' },
        { type: 'separator' },
        { role: 'hide' },
        { role: 'hideOthers' },
        { role: 'unhide' },
        { type: 'separator' },
        { role: 'quit' },
      ],
    },
    { role: 'fileMenu' },
    { role: 'editMenu' },
    { role: 'viewMenu' },
    { role: 'windowMenu' },
  ]
}
