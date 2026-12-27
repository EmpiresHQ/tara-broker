import AppKit
import CoreGraphics
import CoreImage
import CoreImage.CIFilterBuiltins
import Foundation
import Testing
@testable import TaraControl

private typealias PixelBounds = (minX: Int, minY: Int, maxX: Int, maxY: Int)

private let expectedQuietZoneModules = 4

private struct RGBAImage {
    let width: Int
    let height: Int
    let pixels: [UInt8]

    init(width: Int, height: Int, pixels: [UInt8]) {
        self.width = width
        self.height = height
        self.pixels = pixels
    }

    init?(_ image: CGImage) {
        guard let cfData = image.dataProvider?.data else {
            return nil
        }
        let bytes = [UInt8](cfData as Data)
        let width = image.width
        let height = image.height
        guard image.bitsPerPixel == 32,
              width > 0,
              height > 0,
              bytes.count >= image.bytesPerRow * height
        else {
            return nil
        }
        var packed = [UInt8](repeating: 0, count: width * height * 4)
        for y in 0..<height {
            let rowStart = y * image.bytesPerRow
            for i in 0..<(width * 4) {
                packed[y * width * 4 + i] = bytes[rowStart + i]
            }
        }
        self.width = width
        self.height = height
        self.pixels = packed
    }

    func isDark(x: Int, y: Int) -> Bool {
        let offset = (y * width + x) * 4
        let sum = Int(pixels[offset]) + Int(pixels[offset + 1]) + Int(pixels[offset + 2])
        return sum < 384
    }

    func isPureBlackOrWhite(x: Int, y: Int) -> Bool {
        let offset = (y * width + x) * 4
        let red = pixels[offset]
        let green = pixels[offset + 1]
        let blue = pixels[offset + 2]
        let alpha = pixels[offset + 3]
        guard alpha == 255 else {
            return false
        }
        let black = red == 0 && green == 0 && blue == 0
        let white = red == 255 && green == 255 && blue == 255
        return black || white
    }

    func darkBounds() -> PixelBounds? {
        var minX = width
        var minY = height
        var maxX = -1
        var maxY = -1
        for y in 0..<height {
            for x in 0..<width where isDark(x: x, y: y) {
                minX = min(minX, x)
                minY = min(minY, y)
                maxX = max(maxX, x)
                maxY = max(maxY, y)
            }
        }
        guard maxX >= minX, maxY >= minY else {
            return nil
        }
        return (minX, minY, maxX, maxY)
    }
}

private func flattenOnWhite(_ image: CGImage) -> RGBAImage? {
    let width = image.width
    let height = image.height
    guard width > 0, height > 0 else {
        return nil
    }
    let bytesPerRow = width * 4
    var pixels = [UInt8](repeating: 255, count: bytesPerRow * height)
    let drew = pixels.withUnsafeMutableBufferPointer { buffer -> Bool in
        guard let base = buffer.baseAddress,
              let context = CGContext(
                  data: UnsafeMutableRawPointer(base),
                  width: width,
                  height: height,
                  bitsPerComponent: 8,
                  bytesPerRow: bytesPerRow,
                  space: CGColorSpaceCreateDeviceRGB(),
                  bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
                      | CGBitmapInfo.byteOrder32Big.rawValue
              )
        else {
            return false
        }
        context.setFillColor(CGColor(red: 1, green: 1, blue: 1, alpha: 1))
        context.fill(CGRect(x: 0, y: 0, width: width, height: height))
        context.interpolationQuality = .none
        context.draw(image, in: CGRect(x: 0, y: 0, width: width, height: height))
        return true
    }
    guard drew else {
        return nil
    }
    return RGBAImage(width: width, height: height, pixels: pixels)
}

private func rawDeviceLinkModules(for text: String) -> [[Bool]]? {
    guard let message = text.data(using: .utf8) else {
        return nil
    }
    let filter = CIFilter.qrCodeGenerator()
    filter.message = message
    filter.correctionLevel = "M"
    guard let output = filter.outputImage else {
        return nil
    }
    let context = CIContext()
    guard let cgImage = context.createCGImage(output, from: output.extent),
          let flat = flattenOnWhite(cgImage),
          let bounds = flat.darkBounds()
    else {
        return nil
    }
    let columns = bounds.maxX - bounds.minX + 1
    let rows = bounds.maxY - bounds.minY + 1
    guard columns == rows, columns > 0 else {
        return nil
    }
    var modules = [[Bool]](
        repeating: [Bool](repeating: false, count: columns),
        count: rows
    )
    for row in 0..<rows {
        for col in 0..<columns {
            modules[row][col] = flat.isDark(
                x: bounds.minX + col,
                y: bounds.minY + row
            )
        }
    }
    return modules
}

private func sampleModules(
    in image: RGBAImage,
    bounds: PixelBounds,
    rows: Int,
    columns: Int,
    modulePixels: Int
) -> [[Bool]] {
    var modules = [[Bool]](
        repeating: [Bool](repeating: false, count: columns),
        count: rows
    )
    for row in 0..<rows {
        let y = bounds.minY + row * modulePixels + modulePixels / 2
        for col in 0..<columns {
            let x = bounds.minX + col * modulePixels + modulePixels / 2
            modules[row][col] = image.isDark(x: x, y: y)
        }
    }
    return modules
}

private func hasQuietZone(
    _ image: RGBAImage,
    bounds: PixelBounds,
    modulePixels: Int
) -> Bool {
    let margin = expectedQuietZoneModules * modulePixels
    return bounds.minX >= margin
        && bounds.minY >= margin
        && image.width - 1 - bounds.maxX >= margin
        && image.height - 1 - bounds.maxY >= margin
}

private func allPixelsSharp(_ image: RGBAImage) -> Bool {
    for y in 0..<image.height {
        for x in 0..<image.width where !image.isPureBlackOrWhite(x: x, y: y) {
            return false
        }
    }
    return true
}

private func hasFinder(_ modules: [[Bool]], row: Int, col: Int) -> Bool {
    guard row >= 0, col >= 0,
          row + 7 <= modules.count,
          col + 7 <= modules[0].count
    else {
        return false
    }
    for r in 0..<7 {
        for c in 0..<7 {
            let border = r == 0 || r == 6 || c == 0 || c == 6
            let center = (2...4).contains(r) && (2...4).contains(c)
            if modules[row + r][col + c] != (border || center) {
                return false
            }
        }
    }
    return true
}

private func testQRModules() -> [[Bool]] {
    let count = 21
    var modules = [[Bool]](
        repeating: [Bool](repeating: false, count: count),
        count: count
    )
    func setFinder(row: Int, col: Int) {
        for r in 0..<7 {
            for c in 0..<7 {
                let border = r == 0 || r == 6 || c == 0 || c == 6
                let center = (2...4).contains(r) && (2...4).contains(c)
                modules[row + r][col + c] = border || center
            }
        }
    }
    setFinder(row: 0, col: 0)
    setFinder(row: 0, col: count - 7)
    setFinder(row: count - 7, col: 0)
    for i in 8..<(count - 8) {
        let dark = i % 2 == 0
        modules[6][i] = dark
        modules[i][6] = dark
    }
    for r in 0..<count {
        for c in 0..<count {
            let reserved = (r < 8 && c < 8)
                || (r < 8 && c >= count - 8)
                || (r >= count - 8 && c < 8)
                || r == 6
                || c == 6
            if !reserved {
                modules[r][c] = ((r * 31 + c * 17 + r * c * 3) % 7) < 3
            }
        }
    }
    return modules
}

private func pngBase64(pixels: [UInt8], width: Int, height: Int) -> String? {
    guard width > 0, height > 0, pixels.count == width * height * 4 else {
        return nil
    }
    guard let provider = CGDataProvider(data: Data(pixels) as CFData) else {
        return nil
    }
    let bitmapInfo = CGBitmapInfo(
        rawValue: CGImageAlphaInfo.premultipliedLast.rawValue
            | CGBitmapInfo.byteOrder32Big.rawValue
    )
    guard let image = CGImage(
        width: width,
        height: height,
        bitsPerComponent: 8,
        bitsPerPixel: 32,
        bytesPerRow: width * 4,
        space: CGColorSpaceCreateDeviceRGB(),
        bitmapInfo: bitmapInfo,
        provider: provider,
        decode: nil,
        shouldInterpolate: false,
        intent: .defaultIntent
    ) else {
        return nil
    }
    let representation = NSBitmapImageRep(cgImage: image)
    guard let data = representation.representation(using: .png, properties: [:]) else {
        return nil
    }
    return data.base64EncodedString()
}

private func pngBase64(modules: [[Bool]], moduleSize: Int) -> String? {
    let count = modules.count
    let width = count * moduleSize
    let height = width
    var pixels = [UInt8](repeating: 255, count: width * height * 4)
    for row in 0..<count {
        for col in 0..<count where modules[row][col] {
            let startX = col * moduleSize
            let startY = row * moduleSize
            for dy in 0..<moduleSize {
                var offset = ((startY + dy) * width + startX) * 4
                for _ in 0..<moduleSize {
                    pixels[offset] = 0
                    pixels[offset + 1] = 0
                    pixels[offset + 2] = 0
                    pixels[offset + 3] = 255
                    offset += 4
                }
            }
        }
    }
    return pngBase64(pixels: pixels, width: width, height: height)
}

private func resizedQRPixels(modules: [[Bool]], side: Int) -> [UInt8]? {
    let count = modules.count
    guard count > 0, side > 0 else {
        return nil
    }
    var pixels = [UInt8](repeating: 255, count: side * side * 4)
    for y in 0..<side {
        let row = y * count / side
        for x in 0..<side {
            let col = x * count / side
            guard modules[row][col] else {
                continue
            }
            let offset = (y * side + x) * 4
            pixels[offset] = 0
            pixels[offset + 1] = 0
            pixels[offset + 2] = 0
            pixels[offset + 3] = 255
        }
    }
    return pixels
}

private func matchesRegion(
    _ image: RGBAImage,
    originX: Int,
    originY: Int,
    pixels: [UInt8],
    width: Int,
    height: Int
) -> Bool {
    guard originX >= 0, originY >= 0,
          originX + width <= image.width,
          originY + height <= image.height,
          pixels.count == width * height * 4
    else {
        return false
    }
    for y in 0..<height {
        for x in 0..<width {
            let target = ((originY + y) * image.width + originX + x) * 4
            let source = (y * width + x) * 4
            for i in 0..<4 where image.pixels[target + i] != pixels[source + i] {
                return false
            }
        }
    }
    return true
}

@Suite("QR code rendering")
struct QRCodeRendererTests {
    @Test func deviceLinkHasQuietZoneAndCompleteSymbol() throws {
        let link = "smart-id://example.invalid/login"
        guard let raw = rawDeviceLinkModules(for: link) else {
            Issue.record("could not generate the raw QR")
            return
        }
        guard let cgImage = QRCodeRenderer.cgImage(forDeviceLink: link, side: 240),
              let rendered = RGBAImage(cgImage)
        else {
            Issue.record("could not render the device link QR")
            return
        }
        let rows = raw.count
        guard let columns = raw.first?.count, columns > 0, columns == rows else {
            Issue.record("the raw QR is not square")
            return
        }
        #expect(cgImage.width <= 240)
        #expect(cgImage.height <= 240)
        #expect(allPixelsSharp(rendered))
        guard let bounds = rendered.darkBounds() else {
            Issue.record("the rendered QR has no dark modules")
            return
        }
        let symbolWidth = bounds.maxX - bounds.minX + 1
        let symbolHeight = bounds.maxY - bounds.minY + 1
        #expect(symbolWidth == symbolHeight)
        #expect(symbolWidth % columns == 0)
        guard symbolWidth % columns == 0 else {
            return
        }
        let modulePixels = symbolWidth / columns
        #expect(modulePixels >= 1)
        #expect(hasQuietZone(rendered, bounds: bounds, modulePixels: modulePixels))
        #expect(
            modulePixels == max(
                1,
                240 / (columns + 2 * expectedQuietZoneModules)
            )
        )
        let renderedModules = sampleModules(
            in: rendered,
            bounds: bounds,
            rows: rows,
            columns: columns,
            modulePixels: modulePixels
        )
        #expect(renderedModules == raw)
        #expect(hasFinder(renderedModules, row: 0, col: 0))
        #expect(hasFinder(renderedModules, row: 0, col: columns - 7))
        #expect(hasFinder(renderedModules, row: rows - 7, col: 0))
        #expect(!hasFinder(renderedModules, row: rows - 7, col: columns - 7))
    }

    @Test func borderlessPNGHasQuietZoneAndCompleteSymbol() throws {
        let source = testQRModules()
        let sourceModulePixels = 4
        guard let encoded = pngBase64(modules: source, moduleSize: sourceModulePixels) else {
            Issue.record("could not build the borderless QR PNG")
            return
        }
        guard let cgImage = QRCodeRenderer.cgImage(forQRPNG: encoded, side: 240),
              let rendered = RGBAImage(cgImage)
        else {
            Issue.record("could not render the QR PNG")
            return
        }
        let columns = source.count
        let rows = source.count
        #expect(cgImage.width <= 240)
        #expect(cgImage.height <= 240)
        #expect(allPixelsSharp(rendered))
        guard let bounds = rendered.darkBounds() else {
            Issue.record("the rendered PNG has no dark modules")
            return
        }
        let symbolWidth = bounds.maxX - bounds.minX + 1
        let symbolHeight = bounds.maxY - bounds.minY + 1
        #expect(symbolWidth == symbolHeight)
        #expect(symbolWidth % columns == 0)
        guard symbolWidth % columns == 0 else {
            return
        }
        let modulePixels = symbolWidth / columns
        #expect(modulePixels >= 1)
        #expect(hasQuietZone(rendered, bounds: bounds, modulePixels: modulePixels))
        #expect(
            modulePixels == max(
                1,
                240 / (columns + 2 * expectedQuietZoneModules)
            )
        )
        let renderedModules = sampleModules(
            in: rendered,
            bounds: bounds,
            rows: rows,
            columns: columns,
            modulePixels: modulePixels
        )
        #expect(renderedModules == source)
        #expect(hasFinder(renderedModules, row: 0, col: 0))
        #expect(hasFinder(renderedModules, row: 0, col: columns - 7))
        #expect(hasFinder(renderedModules, row: rows - 7, col: 0))
        #expect(!hasFinder(renderedModules, row: rows - 7, col: columns - 7))
    }

    @Test func resizedBorderlessPNGKeepsSymbolAndFullQuietZone() throws {
        let source = testQRModules()
        let moduleCount = source.count
        for side in [100, 256] {
            guard let sourcePixels = resizedQRPixels(modules: source, side: side) else {
                Issue.record("could not resize the QR modules to \(side)")
                return
            }
            guard let encoded = pngBase64(
                pixels: sourcePixels,
                width: side,
                height: side
            ) else {
                Issue.record("could not build the resized QR PNG at \(side)")
                return
            }
            guard let cgImage = QRCodeRenderer.cgImage(forQRPNG: encoded, side: 240),
                  let rendered = RGBAImage(cgImage)
            else {
                Issue.record("could not render the resized QR PNG at \(side)")
                return
            }
            #expect(allPixelsSharp(rendered))
            guard let bounds = rendered.darkBounds() else {
                Issue.record("the rendered resized PNG has no dark modules")
                return
            }
            let symbolWidth = bounds.maxX - bounds.minX + 1
            let symbolHeight = bounds.maxY - bounds.minY + 1
            #expect(symbolWidth == side)
            #expect(symbolHeight == side)
            let maxModulePixels = (side + moduleCount - 1) / moduleCount
            let minimumMargin = expectedQuietZoneModules * maxModulePixels
            #expect(bounds.minX >= minimumMargin)
            #expect(bounds.minY >= minimumMargin)
            #expect(rendered.width - 1 - bounds.maxX >= minimumMargin)
            #expect(rendered.height - 1 - bounds.maxY >= minimumMargin)
            #expect(matchesRegion(
                rendered,
                originX: bounds.minX,
                originY: bounds.minY,
                pixels: sourcePixels,
                width: side,
                height: side
            ))
        }
    }
}
