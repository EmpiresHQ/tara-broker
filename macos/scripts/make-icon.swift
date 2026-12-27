import CoreGraphics
import Darwin
import Foundation
import ImageIO

struct IconError: Error, CustomStringConvertible {
    let description: String
}

func fail(_ message: String) -> Never {
    fputs("make-icon: \(message)\n", stderr)
    exit(1)
}

func renderIcon(pixels: Int, to url: URL) throws {
    let side = CGFloat(pixels)
    guard let colorSpace = CGColorSpace(name: CGColorSpace.sRGB) else {
        throw IconError(description: "sRGB color space is not available")
    }
    guard let context = CGContext(
        data: nil,
        width: pixels,
        height: pixels,
        bitsPerComponent: 8,
        bytesPerRow: 0,
        space: colorSpace,
        bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
    ) else {
        throw IconError(description: "cannot create a \(pixels)px bitmap")
    }

    context.setShouldAntialias(true)

    let margin = side * 0.09
    let square = CGRect(
        x: margin,
        y: margin,
        width: side - 2 * margin,
        height: side - 2 * margin
    )
    let corner = square.width * 0.225
    let rounded = CGPath(
        roundedRect: square,
        cornerWidth: corner,
        cornerHeight: corner,
        transform: nil
    )
    guard let background = CGColor(
        colorSpace: colorSpace,
        components: [0.12, 0.16, 0.20, 1.0]
    ) else {
        throw IconError(description: "cannot create the background color")
    }
    context.setFillColor(background)
    context.addPath(rounded)
    context.fillPath()

    let tWidth = side * 0.48
    let tHeight = side * 0.54
    let barHeight = side * 0.13
    let stemWidth = side * 0.15
    let left = (side - tWidth) / 2
    let bottom = (side - tHeight) / 2
    let top = bottom + tHeight

    context.setFillColor(CGColor(gray: 1.0, alpha: 1.0))
    context.fill(CGRect(
        x: (side - stemWidth) / 2,
        y: bottom,
        width: stemWidth,
        height: tHeight
    ))
    context.fill(CGRect(
        x: left,
        y: top - barHeight,
        width: tWidth,
        height: barHeight
    ))

    guard let image = context.makeImage() else {
        throw IconError(description: "cannot render the \(pixels)px image")
    }
    guard let destination = CGImageDestinationCreateWithURL(
        url as CFURL,
        "public.png" as CFString,
        1,
        nil
    ) else {
        throw IconError(description: "cannot open \(url.path) for writing")
    }
    CGImageDestinationAddImage(destination, image, nil)
    guard CGImageDestinationFinalize(destination) else {
        throw IconError(description: "cannot write \(url.path)")
    }
}

let arguments = CommandLine.arguments
guard arguments.count == 2, !arguments[1].isEmpty else {
    fail("usage: swift scripts/make-icon.swift <out.iconset>")
}
let iconset = URL(fileURLWithPath: arguments[1], isDirectory: true)
guard iconset.pathExtension == "iconset" else {
    fail("output must be an .iconset directory")
}

let files: [(String, Int)] = [
    ("icon_16x16.png", 16),
    ("icon_16x16@2x.png", 32),
    ("icon_32x32.png", 32),
    ("icon_32x32@2x.png", 64),
    ("icon_128x128.png", 128),
    ("icon_128x128@2x.png", 256),
    ("icon_256x256.png", 256),
    ("icon_256x256@2x.png", 512),
    ("icon_512x512.png", 512),
    ("icon_512x512@2x.png", 1024),
]

do {
    try FileManager.default.createDirectory(
        at: iconset,
        withIntermediateDirectories: true
    )
    for (name, pixels) in files {
        try renderIcon(pixels: pixels, to: iconset.appendingPathComponent(name))
    }
} catch {
    fail("\(error)")
}
