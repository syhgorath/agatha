// Agatha.app simgesini çizer (1024×1024 PNG): bir görevin dallanıp birleşen planı.
// Kullanım: swift packaging/macos/icon.swift cikti.png
import AppKit

let cs = CGColorSpace(name: CGColorSpace.sRGB)!
let ctx = CGContext(data: nil, width: 1024, height: 1024, bitsPerComponent: 8, bytesPerRow: 0, space: cs,
                    bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
func rgb(_ hex: UInt32, _ a: CGFloat = 1) -> CGColor {
    CGColor(srgbRed: CGFloat(hex >> 16 & 0xff) / 255, green: CGFloat(hex >> 8 & 0xff) / 255, blue: CGFloat(hex & 0xff) / 255, alpha: a)
}

// macOS simge ızgarası: 824 px kare, 100 px kenar.
let tile = CGPath(roundedRect: CGRect(x: 100, y: 100, width: 824, height: 824), cornerWidth: 186, cornerHeight: 186, transform: nil)
ctx.saveGState()
ctx.setShadow(offset: CGSize(width: 0, height: -10), blur: 28, color: rgb(0, 0.3))
ctx.addPath(tile); ctx.setFillColor(rgb(0x17201e)); ctx.fillPath()
ctx.restoreGState()
ctx.saveGState()
ctx.addPath(tile); ctx.clip()
ctx.drawLinearGradient(CGGradient(colorsSpace: cs, colors: [rgb(0x25403a), rgb(0x141a19)] as CFArray, locations: nil)!,
                       start: CGPoint(x: 300, y: 924), end: CGPoint(x: 720, y: 100), options: [])
ctx.restoreGState()

let top = CGPoint(x: 512, y: 706), left = CGPoint(x: 312, y: 512), right = CGPoint(x: 712, y: 512), bottom = CGPoint(x: 512, y: 318)
ctx.setStrokeColor(rgb(0x7cc9b5)); ctx.setLineWidth(34); ctx.setLineCap(.round)
for (a, b) in [(top, left), (top, right), (left, bottom), (right, bottom)] {
    ctx.move(to: a); ctx.addLine(to: b)
}
ctx.strokePath()
func node(_ p: CGPoint, _ r: CGFloat, _ color: UInt32) {
    ctx.setFillColor(rgb(0x17201e)); ctx.fillEllipse(in: CGRect(x: p.x - r - 22, y: p.y - r - 22, width: 2 * r + 44, height: 2 * r + 44))
    ctx.setFillColor(rgb(color)); ctx.fillEllipse(in: CGRect(x: p.x - r, y: p.y - r, width: 2 * r, height: 2 * r))
}
node(top, 72, 0xffffff); node(left, 62, 0x7cc9b5); node(right, 62, 0x7cc9b5); node(bottom, 72, 0xf0b35a)

let png = NSBitmapImageRep(cgImage: ctx.makeImage()!).representation(using: .png, properties: [:])!
try png.write(to: URL(fileURLWithPath: CommandLine.arguments[1]))
