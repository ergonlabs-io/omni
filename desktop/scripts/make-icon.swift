import AppKit
// Apple's macOS icon grid: 1024 canvas, an 824 rounded tile centred, corner radius ~185.
let args = CommandLine.arguments
let src = NSImage(contentsOfFile: args[1])!
let out = args[2]
let canvas = 1024.0, tile = 824.0, radius = 185.0, crop = 0.10 // trim 10% of the logo's margin each side
let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: Int(canvas), pixelsHigh: Int(canvas), bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
NSGraphicsContext.saveGraphicsState()
NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
NSGraphicsContext.current!.imageInterpolation = .high
let o = (canvas - tile) / 2
let rect = NSRect(x: o, y: o, width: tile, height: tile)
NSBezierPath(roundedRect: rect, xRadius: radius, yRadius: radius).addClip()
let s = src.size
let from = NSRect(x: s.width * crop, y: s.height * crop, width: s.width * (1 - 2 * crop), height: s.height * (1 - 2 * crop))
src.draw(in: rect, from: from, operation: .copy, fraction: 1.0)
NSGraphicsContext.restoreGraphicsState()
try! rep.representation(using: .png, properties: [:])!.write(to: URL(fileURLWithPath: out))
