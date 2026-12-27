import AppKit
import CoreGraphics
import CoreImage
import CoreImage.CIFilterBuiltins
import ImageIO

public enum QRCodeRenderer {
    public static let quietZoneModules = 4

    private static let ciContext = CIContext()

    private struct FlatImage {
        let width: Int
        let height: Int
        let pixels: [UInt8]
        let dark: [Bool]
    }

    private struct Bounds {
        let minX: Int
        let minY: Int
        let maxX: Int
        let maxY: Int
    }

    public static func image(forDeviceLink text: String, side: CGFloat = 240) -> NSImage? {
        guard let cgImage = cgImage(forDeviceLink: text, side: side) else {
            return nil
        }
        return NSImage(cgImage: cgImage, size: NSSize(width: cgImage.width, height: cgImage.height))
    }

    public static func image(forQRPNG encoded: String, side: CGFloat = 240) -> NSImage? {
        guard let cgImage = cgImage(forQRPNG: encoded, side: side) else {
            return nil
        }
        return NSImage(cgImage: cgImage, size: NSSize(width: cgImage.width, height: cgImage.height))
    }

    static func cgImage(forDeviceLink text: String, side: CGFloat = 240) -> CGImage? {
        guard let modules = deviceLinkModules(for: text) else {
            return nil
        }
        return draw(modules: modules, side: side)
    }

    static func cgImage(forQRPNG encoded: String, side: CGFloat = 240) -> CGImage? {
        guard let data = Data(base64Encoded: encoded),
              let source = CGImageSourceCreateWithData(data as CFData, nil),
              let image = CGImageSourceCreateImageAtIndex(source, 0, nil),
              let flat = flattenedOnWhite(image)
        else {
            return nil
        }
        if let modules = extractModules(from: flat),
           let rendered = draw(modules: modules, side: side) {
            return rendered
        }
        return preserveWithQuietZone(flat)
    }

    private static func deviceLinkModules(for text: String) -> [[Bool]]? {
        guard let data = text.data(using: .utf8) else {
            return nil
        }
        let filter = CIFilter.qrCodeGenerator()
        filter.message = data
        filter.correctionLevel = "M"
        guard let output = filter.outputImage,
              let image = ciContext.createCGImage(output, from: output.extent),
              let flat = flattenedOnWhite(image)
        else {
            return nil
        }
        return extractModules(from: flat)
    }

    private static func flattenedOnWhite(_ image: CGImage) -> FlatImage? {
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
        var dark = [Bool](repeating: false, count: width * height)
        for y in 0..<height {
            for x in 0..<width {
                let offset = (y * width + x) * 4
                let sum = Int(pixels[offset]) + Int(pixels[offset + 1]) + Int(pixels[offset + 2])
                dark[y * width + x] = sum < 384
            }
        }
        return FlatImage(width: width, height: height, pixels: pixels, dark: dark)
    }

    private static func darkBounds(in image: FlatImage) -> Bounds? {
        let width = image.width
        let height = image.height
        var minX = width
        var minY = height
        var maxX = -1
        var maxY = -1
        for y in 0..<height {
            for x in 0..<width where image.dark[y * width + x] {
                minX = min(minX, x)
                minY = min(minY, y)
                maxX = max(maxX, x)
                maxY = max(maxY, y)
            }
        }
        guard maxX >= minX, maxY >= minY else {
            return nil
        }
        return Bounds(minX: minX, minY: minY, maxX: maxX, maxY: maxY)
    }

    private static func extractModules(from image: FlatImage) -> [[Bool]]? {
        let width = image.width
        guard let bounds = darkBounds(in: image) else {
            return nil
        }
        let symbolWidth = bounds.maxX - bounds.minX + 1
        let symbolHeight = bounds.maxY - bounds.minY + 1
        guard let module = moduleSize(in: image, bounds: bounds) else {
            return nil
        }
        guard symbolWidth % module == 0, symbolHeight % module == 0 else {
            return nil
        }
        let columns = symbolWidth / module
        let rows = symbolHeight / module
        guard columns == rows, columns > 0 else {
            return nil
        }
        var cells = [[Bool]](
            repeating: [Bool](repeating: false, count: columns),
            count: rows
        )
        for row in 0..<rows {
            let startY = bounds.minY + row * module
            for col in 0..<columns {
                let startX = bounds.minX + col * module
                let expected = image.dark[
                    (startY + module / 2) * width + startX + module / 2
                ]
                for dy in 0..<module {
                    let rowOffset = (startY + dy) * width + startX
                    for dx in 0..<module where image.dark[rowOffset + dx] != expected {
                        return nil
                    }
                }
                cells[row][col] = expected
            }
        }
        guard hasFinderPattern(cells, row: 0, col: 0),
              hasFinderPattern(cells, row: 0, col: columns - 7),
              hasFinderPattern(cells, row: rows - 7, col: 0)
        else {
            return nil
        }
        return cells
    }

    private static func hasFinderPattern(_ modules: [[Bool]], row: Int, col: Int) -> Bool {
        guard row >= 0, col >= 0,
              row + 7 <= modules.count,
              let first = modules.first,
              col + 7 <= first.count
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

    private static func moduleSize(in image: FlatImage, bounds: Bounds) -> Int? {
        let width = image.width
        let minX = bounds.minX
        let maxX = bounds.maxX
        let minY = bounds.minY
        let maxY = bounds.maxY
        let symbolWidth = maxX - minX + 1
        let symbolHeight = maxY - minY + 1
        var divisor = 0
        for y in minY...maxY {
            var run = 1
            var previous = image.dark[y * width + minX]
            if minX < maxX {
                for x in (minX + 1)...maxX {
                    let current = image.dark[y * width + x]
                    if current == previous {
                        run += 1
                    } else {
                        divisor = greatestCommonDivisor(divisor, run)
                        previous = current
                        run = 1
                    }
                }
            }
            divisor = greatestCommonDivisor(divisor, run)
        }
        for x in minX...maxX {
            var run = 1
            var previous = image.dark[minY * width + x]
            if minY < maxY {
                for y in (minY + 1)...maxY {
                    let current = image.dark[y * width + x]
                    if current == previous {
                        run += 1
                    } else {
                        divisor = greatestCommonDivisor(divisor, run)
                        previous = current
                        run = 1
                    }
                }
            }
            divisor = greatestCommonDivisor(divisor, run)
        }
        if divisor > 0 && symbolWidth % divisor == 0 && symbolHeight % divisor == 0 {
            let columns = symbolWidth / divisor
            if columns == symbolHeight / divisor && isQRModuleCount(columns) {
                return divisor
            }
        }
        for candidate in stride(from: min(symbolWidth, symbolHeight), through: 1, by: -1) {
            guard symbolWidth % candidate == 0, symbolHeight % candidate == 0 else {
                continue
            }
            let columns = symbolWidth / candidate
            if columns == symbolHeight / candidate && isQRModuleCount(columns) {
                return candidate
            }
        }
        if divisor > 0 && symbolWidth % divisor == 0 && symbolHeight % divisor == 0 {
            return divisor
        }
        return nil
    }

    private static func isQRModuleCount(_ count: Int) -> Bool {
        count >= 21 && count <= 177 && (count - 21) % 4 == 0
    }

    private static func greatestCommonDivisor(_ a: Int, _ b: Int) -> Int {
        var x = abs(a)
        var y = abs(b)
        while y != 0 {
            let remainder = x % y
            x = y
            y = remainder
        }
        return x
    }

    private static func preserveWithQuietZone(_ image: FlatImage) -> CGImage? {
        guard let bounds = darkBounds(in: image) else {
            return nil
        }
        let symbolWidth = bounds.maxX - bounds.minX + 1
        let symbolHeight = bounds.maxY - bounds.minY + 1
        let symbolSide = max(symbolWidth, symbolHeight)
        // A QR symbol is at least 21 modules wide; rounding up gives a
        // conservative margin even when the picture was resized unevenly.
        let moduleEstimate = max(1, (symbolSide + 20) / 21)
        let margin = quietZoneModules * moduleEstimate
        let outWidth = image.width + margin * 2
        let outHeight = image.height + margin * 2
        let outBytesPerRow = outWidth * 4
        var pixels = [UInt8](repeating: 255, count: outBytesPerRow * outHeight)
        let sourceBytesPerRow = image.width * 4
        for y in 0..<image.height {
            let sourceStart = y * sourceBytesPerRow
            let destinationStart = (margin + y) * outBytesPerRow + margin * 4
            for i in 0..<sourceBytesPerRow {
                pixels[destinationStart + i] = image.pixels[sourceStart + i]
            }
        }
        return makeImage(pixels: pixels, width: outWidth, height: outHeight)
    }

    private static func draw(modules: [[Bool]], side: CGFloat) -> CGImage? {
        let moduleCount = modules.count
        guard moduleCount > 0, modules.allSatisfy({ $0.count == moduleCount }) else {
            return nil
        }
        let totalModules = moduleCount + quietZoneModules * 2
        let target = max(1, Int(side.rounded(.down)))
        let scale = max(1, target / totalModules)
        let gridSide = totalModules * scale
        let canvasSide = max(target, gridSide)
        let spare = canvasSide - gridSide
        let origin = spare / 2 + quietZoneModules * scale
        let bytesPerRow = canvasSide * 4
        var pixels = [UInt8](repeating: 255, count: bytesPerRow * canvasSide)
        for row in 0..<moduleCount {
            for col in 0..<moduleCount where modules[row][col] {
                let startX = origin + col * scale
                let startY = origin + row * scale
                for dy in 0..<scale {
                    var offset = (startY + dy) * bytesPerRow + startX * 4
                    for _ in 0..<scale {
                        pixels[offset] = 0
                        pixels[offset + 1] = 0
                        pixels[offset + 2] = 0
                        pixels[offset + 3] = 255
                        offset += 4
                    }
                }
            }
        }
        return makeImage(pixels: pixels, width: canvasSide, height: canvasSide)
    }

    private static func makeImage(pixels: [UInt8], width: Int, height: Int) -> CGImage? {
        guard width > 0, height > 0 else {
            return nil
        }
        guard let provider = CGDataProvider(data: Data(pixels) as CFData) else {
            return nil
        }
        let bitmapInfo = CGBitmapInfo(
            rawValue: CGImageAlphaInfo.premultipliedLast.rawValue
                | CGBitmapInfo.byteOrder32Big.rawValue
        )
        return CGImage(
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
        )
    }
}
