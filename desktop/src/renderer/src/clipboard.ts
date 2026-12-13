// Copying. In the app it goes through the main process (the page holds no clipboard
// permission); in a plain browser, the gallery's, through the page's own clipboard.

export async function copyText(text: string): Promise<void> {
  const bridge = window.omni?.clipboard
  if (!bridge) return navigator.clipboard.writeText(text)
  if (!(await bridge.writeText(text))) throw new Error('The clipboard refused it.')
}

export async function copyPng(png: Blob): Promise<void> {
  const bridge = window.omni?.clipboard
  if (!bridge) return navigator.clipboard.write([new ClipboardItem({ 'image/png': png })])
  if (!(await bridge.writeImage(new Uint8Array(await png.arrayBuffer())))) throw new Error('The clipboard refused it.')
}
