#!/usr/bin/env swift
// Draws the icons of the extension's states: small ones into ext/icons/, large ones into docs/icons/.
//   swift tools/icons.swift
import AppKit
import CoreImage

func color(_ hex: UInt32, _ alpha: CGFloat = 1) -> CGColor {
    CGColor(srgbRed: CGFloat(hex >> 16 & 0xff) / 255, green: CGFloat(hex >> 8 & 0xff) / 255,
            blue: CGFloat(hex & 0xff) / 255, alpha: alpha)
}

func fill(_ context: CGContext, _ path: CGPath, _ colors: [CGColor], from: CGPoint, to: CGPoint) {
    let gradient = CGGradient(colorsSpace: CGColorSpace(name: CGColorSpace.sRGB), colors: colors as CFArray,
                              locations: nil)!
    context.saveGState()
    context.addPath(path)
    context.clip()
    context.drawLinearGradient(gradient, start: from, end: to,
                               options: [.drawsBeforeStartLocation, .drawsAfterEndLocation])
    context.restoreGState()
}

let space = CGColorSpace(name: CGColorSpace.sRGB)!
let imaging = CIContext(options: [.workingColorSpace: space, .outputColorSpace: space])

func glow(_ context: CGContext, _ center: CGPoint, _ radius: CGFloat, _ hex: UInt32, _ alpha: CGFloat) {
    let gradient = CGGradient(colorsSpace: space, colors: [color(hex, alpha), color(hex, 0)] as CFArray,
                              locations: nil)!
    context.drawRadialGradient(gradient, startCenter: center, startRadius: 0, endCenter: center,
                               endRadius: radius, options: [])
}

/// A solid ball of colour, there to be seen through the glass.
func orb(_ context: CGContext, _ center: CGPoint, _ radius: CGFloat, _ colors: [CGColor]) {
    let path = CGPath(ellipseIn: CGRect(x: center.x - radius, y: center.y - radius,
                                        width: radius * 2, height: radius * 2), transform: nil)
    fill(context, path, colors, from: CGPoint(x: center.x - radius, y: center.y + radius),
         to: CGPoint(x: center.x + radius, y: center.y - radius))
}

/// Everything drawn so far, frosted.
func blurred(_ context: CGContext, radius: CGFloat) -> CGImage {
    let image = CIImage(cgImage: context.makeImage()!)
    let soft = image.clampedToExtent()
        .applyingFilter("CIGaussianBlur", parameters: ["inputRadius": radius * CGFloat(context.width) / 1024])
        .applyingFilter("CIColorControls", parameters: ["inputSaturation": 1.35, "inputBrightness": 0.02])
    return imaging.createCGImage(soft, from: image.extent)!
}

/// A pane of frosted glass in the shape of `path`.
func glass(_ context: CGContext, _ path: CGPath, tint: CGFloat) {
    let box = path.boundingBox
    let behind = blurred(context, radius: 26)

    context.saveGState()
    context.setShadow(offset: CGSize(width: 0, height: -18), blur: 40, color: color(0x000000, 0.6))
    context.addPath(path)
    context.setFillColor(color(0x000000))
    context.fillPath()
    context.restoreGState()

    context.saveGState()
    context.addPath(path)
    context.clip()
    context.draw(behind, in: CGRect(x: 0, y: 0, width: 1024, height: 1024))
    context.restoreGState()

    // Milkiness, brightest towards the light.
    fill(context, path, [color(0xffffff, tint + 0.16), color(0xffffff, tint), color(0xffffff, tint * 0.4)],
         from: CGPoint(x: box.minX, y: box.maxY), to: CGPoint(x: box.maxX, y: box.minY))

    // The edge catches light at the top left and bottom right.
    context.saveGState()
    context.addPath(path)
    context.setLineWidth(5)
    context.replacePathWithStrokedPath()
    context.clip()
    let edge = CGGradient(colorsSpace: space, colors: [color(0xffffff, 0.95), color(0xffffff, 0.14),
                                                        color(0xffffff, 0.55)] as CFArray, locations: [0, 0.55, 1])!
    context.drawLinearGradient(edge, start: CGPoint(x: box.minX, y: box.maxY),
                               end: CGPoint(x: box.maxX, y: box.minY), options: [])
    context.restoreGState()
}

typealias P = CGPoint
func rounded(_ x: CGFloat, _ y: CGFloat, _ w: CGFloat, _ h: CGFloat, _ r: CGFloat) -> CGPath {
    CGPath(roundedRect: CGRect(x: x, y: y, width: w, height: h), cornerWidth: r, cornerHeight: r, transform: nil)
}
func circle(_ c: P, _ r: CGFloat) -> CGPath { CGPath(ellipseIn: CGRect(x: c.x - r, y: c.y - r, width: 2 * r, height: 2 * r), transform: nil) }
func softPolygon(_ points: [P], _ r: CGFloat) -> CGPath {
    let p = CGMutablePath(), n = points.count
    p.move(to: P(x: (points[n - 1].x + points[0].x) / 2, y: (points[n - 1].y + points[0].y) / 2))
    for i in 0..<n { p.addArc(tangent1End: points[i], tangent2End: points[(i + 1) % n], radius: r) }
    p.closeSubpath(); return p
}
let cyan = [color(0x6ff6ff), color(0x0090e0)], violet = [color(0xc084ff), color(0x3b2bd6)]
let pink = [color(0xff8ac4), color(0xc0267a)], amber = [color(0xffd86b), color(0xff7a2f)], mint = [color(0x8dffd2), color(0x0f9f7a)]
let red = [color(0xff8b7a), color(0xd0243c)], blue = [color(0x7ab8ff), color(0x2348d8)]
func stroke(_ context: CGContext, _ path: CGPath, _ width: CGFloat, _ alpha: CGFloat = 0.92, _ hex: UInt32 = 0xffffff) {
    context.addPath(path); context.setStrokeColor(color(hex, alpha)); context.setLineWidth(width)
    context.setLineCap(.round); context.setLineJoin(.round); context.strokePath()
}
func line(_ points: [P]) -> CGPath { let p = CGMutablePath(); p.addLines(between: points); return p }
func lights(_ c: CGContext, _ a: [CGColor], _ b: [CGColor], flip: Bool = false) {
    orb(c, P(x: flip ? 710 : 320, y: 690), 130, a)
    orb(c, P(x: flip ? 320 : 710, y: 330), 145, b)
}

func render(_ motif: (CGContext) -> Void) -> CGImage {
    let context = CGContext(data: nil, width: 1024, height: 1024, bitsPerComponent: 8, bytesPerRow: 0,
                            space: space, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
    let body = rounded(100, 100, 824, 824, 186)
    context.saveGState(); context.addPath(body); context.clip()
    context.setFillColor(color(0x000000)); context.fill(CGRect(x: 0, y: 0, width: 1024, height: 1024))
    glow(context, P(x: 330, y: 700), 330, 0x00d5ff, 0.30); glow(context, P(x: 720, y: 330), 350, 0x7b4dff, 0.34)
    motif(context)
    context.restoreGState()
    stroke(context, rounded(102, 102, 820, 820, 184), 4, 0.16)
    return context.makeImage()!
}

func png(_ image: CGImage, _ size: Int) -> Data {
    let context = CGContext(data: nil, width: size, height: size, bitsPerComponent: 8, bytesPerRow: 0,
                            space: space, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
    context.interpolationQuality = .high
    context.draw(image, in: CGRect(x: 0, y: 0, width: size, height: size))
    return NSBitmapImageRep(cgImage: context.makeImage()!).representation(using: .png, properties: [:])!
}

enum Sign { case play, dots, bars, alert, plus }
func drawSign(_ c: CGContext, _ s: Sign, _ m: P, _ k: CGFloat, _ hex: UInt32 = 0xffffff) {
    func put(_ p: CGPath) { c.addPath(p); c.setFillColor(color(hex, 0.97)); c.fillPath() }
    switch s {
    case .play: put(softPolygon([P(x: m.x - 75*k, y: m.y + 105*k), P(x: m.x + 115*k, y: m.y), P(x: m.x - 75*k, y: m.y - 105*k)], 22*k))
    case .dots: for i in -1...1 { put(circle(P(x: m.x + CGFloat(i)*105*k, y: m.y), 36*k)) }
    case .bars: for i in [-1, 1] as [CGFloat] { put(rounded(m.x + i*58*k - 29*k, m.y - 100*k, 58*k, 200*k, 20*k)) }
    case .alert: put(rounded(m.x - 29*k, m.y - 28*k, 58*k, 140*k, 27*k)); put(circle(P(x: m.x, y: m.y - 84*k), 33*k))
    case .plus: put(rounded(m.x - 100*k, m.y - 27*k, 200*k, 54*k, 25*k)); put(rounded(m.x - 27*k, m.y - 100*k, 54*k, 200*k, 25*k))
    }
}
struct Look { let name: String; let a: [CGColor]; let b: [CGColor]; let sign: Sign; let lit: [CGColor]? }
let looks = [
    Look(name: "idle", a: cyan, b: violet, sign: .play, lit: nil),
    Look(name: "connecting", a: amber, b: violet, sign: .dots, lit: nil),
    Look(name: "playing", a: mint, b: cyan, sign: .play, lit: mint),
    Look(name: "paused", a: blue, b: violet, sign: .bars, lit: nil),
    Look(name: "access", a: pink, b: violet, sign: .plus, lit: nil),
    Look(name: "error", a: red, b: amber, sign: .alert, lit: red),
]
func large(_ l: Look) -> CGImage {
    render { c in
        lights(c, l.a, l.b)
        glass(c, rounded(202, 340, 620, 400, 64), tint: 0.08)
        if let lit = l.lit { c.saveGState(); c.setAlpha(0.55); fill(c, rounded(236, 374, 552, 332, 40), lit, from: P(x: 236, y: 706), to: P(x: 788, y: 374)); c.restoreGState() }
        drawSign(c, l.sign, P(x: 512, y: 540), 1.0)
        stroke(c, line([P(x: 400, y: 262), P(x: 624, y: 262)]), 30)
    }
}
// For Chrome's toolbar: no margins, a large sign, a thick frame. Otherwise 16 pixels are a mess.
func small(_ l: Look) -> CGImage {
    let c = CGContext(data: nil, width: 1024, height: 1024, bitsPerComponent: 8, bytesPerRow: 0, space: space, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
    let body = rounded(0, 0, 1024, 1024, 236)
    c.addPath(body); c.clip(); c.setFillColor(color(0)); c.fill(CGRect(x: 0, y: 0, width: 1024, height: 1024))
    orb(c, P(x: 190, y: 850), 270, l.a); orb(c, P(x: 860, y: 190), 280, l.b)
    let screen = rounded(100, 250, 824, 620, 110)
    glass(c, screen, tint: 0.05)
    if let lit = l.lit { fill(c, screen, lit, from: P(x: 100, y: 870), to: P(x: 924, y: 250)) } else { c.addPath(screen); c.setFillColor(color(0x05050c, 0.62)); c.fillPath() }
    stroke(c, screen, 58, 0.97)
    stroke(c, line([P(x: 340, y: 130), P(x: 684, y: 130)]), 72, 0.97)
    drawSign(c, l.sign, P(x: 512, y: 560), 1.75)
    return c.makeImage()!
}

let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
let icons = root.appendingPathComponent("ext/icons"), docs = root.appendingPathComponent("docs/icons")
for folder in [icons, docs] { try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true) }
for look in looks {
    try png(large(look), 512).write(to: docs.appendingPathComponent("\(look.name).png"))
    let image = small(look)
    for size in [16, 32, 48, 128] { try png(image, size).write(to: icons.appendingPathComponent("\(look.name)-\(size).png")) }
}
