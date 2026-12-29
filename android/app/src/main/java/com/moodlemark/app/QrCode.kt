package com.moodlemark.app

import android.graphics.Bitmap
import android.graphics.Color

/**
 * Self-contained ISO/IEC 18004 QR Code encoder (Versions 1..10, Error Correction Level M,
 * Byte mode) with zero external library dependencies. Supports payloads up to 213 UTF-8 bytes,
 * covering any MoodleMark sharing URL.
 */
object QrCode {

    // Total data codewords and Reed-Solomon block geometry for Error Correction Level M (V1..V10).
    private data class VersionSpec(
        val version: Int,
        val totalCodewords: Int,
        val ecPerBlock: Int,
        val group1Blocks: Int,
        val group1Data: Int,
        val group2Blocks: Int = 0,
        val group2Data: Int = 0,
        val alignments: IntArray = intArrayOf(),
    ) {
        val dataCapacity: Int get() = group1Blocks * group1Data + group2Blocks * group2Data
        val size: Int get() = 17 + version * 4
    }

    private val SPECS = arrayOf(
        VersionSpec(1, 26, 10, 1, 16, alignments = intArrayOf()),
        VersionSpec(2, 44, 16, 1, 28, alignments = intArrayOf(6, 18)),
        VersionSpec(3, 70, 26, 1, 44, alignments = intArrayOf(6, 22)),
        VersionSpec(4, 100, 18, 2, 32, alignments = intArrayOf(6, 26)),
        VersionSpec(5, 134, 24, 2, 43, alignments = intArrayOf(6, 30)),
        VersionSpec(6, 172, 16, 4, 27, alignments = intArrayOf(6, 34)),
        VersionSpec(7, 196, 18, 4, 31, alignments = intArrayOf(6, 22, 38)),
        VersionSpec(8, 242, 22, 2, 38, 2, 39, alignments = intArrayOf(6, 24, 42)),
        VersionSpec(9, 292, 22, 3, 36, 2, 37, alignments = intArrayOf(6, 26, 46)),
        VersionSpec(10, 346, 26, 4, 43, 1, 44, alignments = intArrayOf(6, 28, 50)),
    )

    // Precomputed GF(256) exp/log tables with primitive polynomial 0x11d.
    private val GF_EXP = IntArray(512)
    private val GF_LOG = IntArray(256)

    init {
        var x = 1
        for (i in 0 until 255) {
            GF_EXP[i] = x
            GF_LOG[x] = i
            x = x shl 1
            if (x >= 256) x = x xor 0x11d
        }
        for (i in 255 until 512) {
            GF_EXP[i] = GF_EXP[i - 255]
        }
    }

    /** Encodes [content] into a boolean square QR matrix (true = dark module). */
    fun encodeMatrix(content: String): Array<BooleanArray> {
        val bytes = content.toByteArray(Charsets.UTF_8)
        val spec = SPECS.firstOrNull { s ->
            val headerBits = 4 + if (s.version <= 9) 8 else 16
            headerBits + bytes.size * 8 <= s.dataCapacity * 8
        } ?: throw IllegalArgumentException("QR payload too long (${bytes.size} bytes)")

        val dataCodewords = encodeDataBytes(bytes, spec)
        val interleaved = buildInterleavedCodewords(dataCodewords, spec)
        val size = spec.size
        val base = Array(size) { BooleanArray(size) }
        val isFunction = Array(size) { BooleanArray(size) }

        placeFunctionPatterns(base, isFunction, spec)
        placeDataBits(base, isFunction, interleaved)

        var bestMask = 0
        var bestPenalty = Int.MAX_VALUE
        var bestGrid = base
        for (mask in 0..7) {
            val candidate = applyMask(base, isFunction, mask)
            writeFormatInfo(candidate, mask)
            if (spec.version >= 7) {
                writeVersionInfo(candidate, spec.version)
            }
            val p = penaltyScore(candidate)
            if (p < bestPenalty) {
                bestPenalty = p
                bestMask = mask
                bestGrid = candidate
            }
        }
        // bestMask already applied in bestGrid.
        return if (bestMask >= 0) bestGrid else base
    }

    /** Renders [content] to an ARGB_8888 [Bitmap] with a 4-module quiet zone. */
    fun renderBitmap(
        content: String,
        targetSizePx: Int = 640,
        darkColor: Int = Color.BLACK,
        lightColor: Int = Color.WHITE,
    ): Bitmap {
        val matrix = encodeMatrix(content)
        val quiet = 4
        val totalModules = matrix.size + quiet * 2
        val scale = (targetSizePx / totalModules).coerceAtLeast(4)
        val dim = totalModules * scale
        val pixels = IntArray(dim * dim) { lightColor }

        for (y in matrix.indices) {
            for (x in matrix.indices) {
                if (!matrix[y][x]) continue
                val startX = (x + quiet) * scale
                val startY = (y + quiet) * scale
                for (dy in 0 until scale) {
                    val rowOff = (startY + dy) * dim + startX
                    for (dx in 0 until scale) {
                        pixels[rowOff + dx] = darkColor
                    }
                }
            }
        }
        return Bitmap.createBitmap(pixels, dim, dim, Bitmap.Config.ARGB_8888)
    }

    private fun encodeDataBytes(bytes: ByteArray, spec: VersionSpec): ByteArray {
        val bits = ArrayList<Int>(spec.dataCapacity * 8)
        fun appendBits(value: Int, count: Int) {
            for (i in count - 1 downTo 0) {
                bits.add((value ushr i) and 1)
            }
        }
        // Byte mode indicator (0100).
        appendBits(0b0100, 4)
        val lenBits = if (spec.version <= 9) 8 else 16
        appendBits(bytes.size, lenBits)
        for (b in bytes) {
            appendBits(b.toInt() and 0xFF, 8)
        }
        val maxBits = spec.dataCapacity * 8
        val termLen = (maxBits - bits.size).coerceAtMost(4)
        appendBits(0, termLen)
        while (bits.size % 8 != 0) bits.add(0)

        val out = ByteArray(spec.dataCapacity)
        var byteIdx = 0
        var i = 0
        while (i < bits.size) {
            var v = 0
            for (b in 0 until 8) {
                v = (v shl 1) or bits[i + b]
            }
            out[byteIdx++] = v.toByte()
            i += 8
        }
        val padBytes = byteArrayOf(0xEC.toByte(), 0x11.toByte())
        var p = 0
        while (byteIdx < out.size) {
            out[byteIdx++] = padBytes[p and 1]
            p++
        }
        return out
    }

    private fun buildInterleavedCodewords(data: ByteArray, spec: VersionSpec): ByteArray {
        val blocksData = ArrayList<ByteArray>(spec.group1Blocks + spec.group2Blocks)
        val blocksEc = ArrayList<ByteArray>(spec.group1Blocks + spec.group2Blocks)
        val gen = rsGeneratorPoly(spec.ecPerBlock)

        var offset = 0
        repeat(spec.group1Blocks) {
            val block = data.copyOfRange(offset, offset + spec.group1Data)
            offset += spec.group1Data
            blocksData.add(block)
            blocksEc.add(rsComputeRemainder(block, gen))
        }
        repeat(spec.group2Blocks) {
            val block = data.copyOfRange(offset, offset + spec.group2Data)
            offset += spec.group2Data
            blocksData.add(block)
            blocksEc.add(rsComputeRemainder(block, gen))
        }

        val out = ByteArray(spec.totalCodewords)
        var outIdx = 0
        val maxDataLen = maxOf(spec.group1Data, spec.group2Data)
        for (col in 0 until maxDataLen) {
            for (b in blocksData) {
                if (col < b.size) out[outIdx++] = b[col]
            }
        }
        for (col in 0 until spec.ecPerBlock) {
            for (ec in blocksEc) {
                out[outIdx++] = ec[col]
            }
        }
        return out
    }

    private fun gfMul(a: Int, b: Int): Int {
        if (a == 0 || b == 0) return 0
        return GF_EXP[GF_LOG[a] + GF_LOG[b]]
    }

    private fun rsGeneratorPoly(degree: Int): IntArray {
        var poly = intArrayOf(1)
        for (i in 0 until degree) {
            val root = GF_EXP[i]
            val next = IntArray(poly.size + 1)
            for (j in poly.indices) {
                next[j] = next[j] xor poly[j]
                next[j + 1] = next[j + 1] xor gfMul(poly[j], root)
            }
            poly = next
        }
        return poly
    }

    private fun rsComputeRemainder(data: ByteArray, gen: IntArray): ByteArray {
        val ecLen = gen.size - 1
        val rem = IntArray(ecLen)
        for (b in data) {
            val factor = (b.toInt() and 0xFF) xor rem[0]
            System.arraycopy(rem, 1, rem, 0, ecLen - 1)
            rem[ecLen - 1] = 0
            if (factor != 0) {
                for (j in 0 until ecLen) {
                    rem[j] = rem[j] xor gfMul(gen[j + 1], factor)
                }
            }
        }
        return ByteArray(ecLen) { rem[it].toByte() }
    }

    private fun placeFunctionPatterns(
        grid: Array<BooleanArray>,
        isFn: Array<BooleanArray>,
        spec: VersionSpec,
    ) {
        val size = spec.size
        fun setFn(x: Int, y: Int, dark: Boolean) {
            if (x in 0 until size && y in 0 until size) {
                grid[y][x] = dark
                isFn[y][x] = true
            }
        }

        // Finder patterns + separators.
        val finderOrigins = arrayOf(0 to 0, (size - 7) to 0, 0 to (size - 7))
        for ((ox, oy) in finderOrigins) {
            for (dy in -1..7) {
                for (dx in -1..7) {
                    val x = ox + dx
                    val y = oy + dy
                    if (x !in 0 until size || y !in 0 until size) continue
                    val dist = maxOf(kotlin.math.abs(dx - 3), kotlin.math.abs(dy - 3))
                    setFn(x, y, dist != 2 && dist != 4)
                }
            }
        }

        // Timing patterns.
        for (i in 0 until size) {
            if (!isFn[6][i]) setFn(i, 6, i % 2 == 0)
            if (!isFn[i][6]) setFn(6, i, i % 2 == 0)
        }

        // Alignment patterns.
        val aligns = spec.alignments
        for (cy in aligns) {
            for (cx in aligns) {
                if (isFn[cy][cx]) continue
                for (dy in -2..2) {
                    for (dx in -2..2) {
                        val dist = maxOf(kotlin.math.abs(dx), kotlin.math.abs(dy))
                        setFn(cx + dx, cy + dy, dist != 1)
                    }
                }
            }
        }

        // Reserve format info areas.
        for (i in 0..8) {
            if (i != 6) {
                setFn(8, i, false)
                setFn(i, 8, false)
            }
        }
        for (i in 0..7) {
            setFn(size - 1 - i, 8, false)
        }
        for (i in 0..6) {
            setFn(8, size - 1 - i, false)
        }
        // Dark module.
        setFn(8, size - 8, true)

        // Reserve version info areas (V7+).
        if (spec.version >= 7) {
            for (i in 0..5) {
                for (j in 0..2) {
                    setFn(size - 11 + j, i, false)
                    setFn(i, size - 11 + j, false)
                }
            }
        }
    }

    private fun placeDataBits(
        grid: Array<BooleanArray>,
        isFn: Array<BooleanArray>,
        codewords: ByteArray,
    ) {
        val size = grid.size
        var bitIdx = 0
        val totalBits = codewords.size * 8
        var upward = true
        var col = size - 1
        while (col > 0) {
            if (col == 6) col--
            for (step in 0 until size) {
                val y = if (upward) size - 1 - step else step
                for (dx in 0..1) {
                    val x = col - dx
                    if (isFn[y][x]) continue
                    val dark = if (bitIdx < totalBits) {
                        ((codewords[bitIdx ushr 3].toInt() ushr (7 - (bitIdx and 7))) and 1) != 0
                    } else {
                        false
                    }
                    grid[y][x] = dark
                    bitIdx++
                }
            }
            upward = !upward
            col -= 2
        }
    }

    private fun applyMask(
        base: Array<BooleanArray>,
        isFn: Array<BooleanArray>,
        mask: Int,
    ): Array<BooleanArray> {
        val size = base.size
        val out = Array(size) { y -> base[y].clone() }
        for (y in 0 until size) {
            for (x in 0 until size) {
                if (isFn[y][x]) continue
                val invert = when (mask) {
                    0 -> (x + y) % 2 == 0
                    1 -> y % 2 == 0
                    2 -> x % 3 == 0
                    3 -> (x + y) % 3 == 0
                    4 -> ((y / 2) + (x / 3)) % 2 == 0
                    5 -> (x * y) % 2 + (x * y) % 3 == 0
                    6 -> ((x * y) % 2 + (x * y) % 3) % 2 == 0
                    else -> ((x + y) % 2 + (x * y) % 3) % 2 == 0
                }
                if (invert) out[y][x] = !out[y][x]
            }
        }
        return out
    }

    private fun writeFormatInfo(grid: Array<BooleanArray>, mask: Int) {
        // Error correction level M = 00.
        val data = (0b00 shl 3) or mask
        var rem = data shl 10
        for (i in 4 downTo 0) {
            if ((rem and (1 shl (i + 10))) != 0) {
                rem = rem xor (0x537 shl i)
            }
        }
        val bits = ((data shl 10) or rem) xor 0x5412
        val size = grid.size

        for (i in 0..5) grid[i][8] = ((bits ushr i) and 1) != 0
        grid[7][8] = ((bits ushr 6) and 1) != 0
        grid[8][8] = ((bits ushr 7) and 1) != 0
        grid[8][7] = ((bits ushr 8) and 1) != 0
        for (i in 9..14) grid[8][14 - i] = ((bits ushr i) and 1) != 0

        for (i in 0..7) grid[8][size - 1 - i] = ((bits ushr i) and 1) != 0
        for (i in 8..14) grid[size - 15 + i][8] = ((bits ushr i) and 1) != 0
    }

    private fun writeVersionInfo(grid: Array<BooleanArray>, version: Int) {
        var rem = version shl 12
        for (i in 5 downTo 0) {
            if ((rem and (1 shl (i + 12))) != 0) {
                rem = rem xor (0x1F25 shl i)
            }
        }
        val bits = (version shl 12) or rem
        val size = grid.size
        for (i in 0 until 18) {
            val bit = ((bits ushr i) and 1) != 0
            val a = size - 11 + (i % 3)
            val b = i / 3
            grid[b][a] = bit
            grid[a][b] = bit
        }
    }

    private fun penaltyScore(grid: Array<BooleanArray>): Int {
        val n = grid.size
        var penalty = 0
        // Rule 1: adjacent modules in row/column of same color.
        for (y in 0 until n) {
            var run = 1
            for (x in 1 until n) {
                if (grid[y][x] == grid[y][x - 1]) {
                    run++
                    if (run == 5) penalty += 3 else if (run > 5) penalty++
                } else {
                    run = 1
                }
            }
        }
        for (x in 0 until n) {
            var run = 1
            for (y in 1 until n) {
                if (grid[y][x] == grid[y - 1][x]) {
                    run++
                    if (run == 5) penalty += 3 else if (run > 5) penalty++
                } else {
                    run = 1
                }
            }
        }
        // Rule 2: 2x2 blocks of same color.
        for (y in 0 until n - 1) {
            for (x in 0 until n - 1) {
                val c = grid[y][x]
                if (c == grid[y][x + 1] && c == grid[y + 1][x] && c == grid[y + 1][x + 1]) {
                    penalty += 3
                }
            }
        }
        // Rule 4: dark/light balance.
        var dark = 0
        for (y in 0 until n) {
            for (x in 0 until n) if (grid[y][x]) dark++
        }
        val k = kotlin.math.abs(dark * 20 - n * n * 10) / (n * n)
        penalty += k * 10
        return penalty
    }
}
