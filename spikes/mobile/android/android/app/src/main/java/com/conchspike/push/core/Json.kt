package com.conchspike.push.core

// A strict, bounded JSON reader and a string writer for the push path (#2866).
// Pure Kotlin, no Android import, so the JVM tests (PushCoreTests) run it on
// the build machine without a test framework or a device.
//
// Strict on purpose: everything it reads came from the network (a push
// distributor, or conchd's answers), so a document with a duplicate key,
// trailing bytes, a lone surrogate or nesting deeper than the bound is
// refused whole rather than read in some lenient way. Numbers are kept as
// their text; JNum.long reads an integer within JavaScript's safe range, as
// pkg/schema's ids are.

sealed interface J

data class JObj(val fields: Map<String, J>) : J

data class JArr(val items: List<J>) : J

data class JStr(val value: String) : J

data class JNum(val text: String) : J {
  // The value as an integer, or null when it has a fraction, an exponent or
  // is outside +-(2^53 - 1).
  val long: Long?
    get() {
      if (!INTEGER.matches(text)) return null
      val v = text.toLongOrNull() ?: return null
      return if (v in -MAX_SAFE..MAX_SAFE) v else null
    }

  private companion object {
    val INTEGER = Regex("-?(0|[1-9][0-9]{0,15})")
    const val MAX_SAFE = 9_007_199_254_740_991L
  }
}

data class JBool(val value: Boolean) : J

object JNull : J

object Json {
  const val MAX_DEPTH = 16

  // parse reads one JSON document, or answers null for anything that is not
  // exactly one well-formed document within the depth bound.
  fun parse(text: String): J? =
    try {
      val p = Parser(text)
      p.ws()
      val v = p.value(0)
      p.ws()
      if (p.i != text.length) null else v
    } catch (e: ParseError) {
      null
    }

  // quote writes s as a JSON string literal. Only ASCII leaves it unescaped,
  // so the body sent is the same whatever the platform's default charset.
  fun quote(s: String): String {
    val b = StringBuilder(s.length + 2)
    b.append('"')
    for (c in s) {
      when {
        c == '"' -> b.append("\\\"")
        c == '\\' -> b.append("\\\\")
        c == '\n' -> b.append("\\n")
        c == '\r' -> b.append("\\r")
        c == '\t' -> b.append("\\t")
        c < ' ' || c > '~' -> b.append(String.format(java.util.Locale.ROOT, "\\u%04x", c.code))
        else -> b.append(c)
      }
    }
    b.append('"')
    return b.toString()
  }

  // obj writes an object of string, number, boolean and null fields, in the
  // order given. Nested values are written by the caller as raw JSON.
  fun obj(vararg fields: Pair<String, Any?>): String =
    fields.joinToString(",", "{", "}") { (k, v) -> quote(k) + ":" + literal(v) }

  private fun literal(v: Any?): String =
    when (v) {
      null -> "null"
      is String -> quote(v)
      is Boolean -> v.toString()
      is Int, is Long -> v.toString()
      is RawJson -> v.text
      else -> throw IllegalArgumentException("unsupported JSON field type")
    }

  private class ParseError : Exception()

  private class Parser(val s: String) {
    var i = 0

    fun fail(): Nothing = throw ParseError()

    fun ws() {
      while (i < s.length && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r')) i++
    }

    fun value(depth: Int): J {
      if (depth > MAX_DEPTH || i >= s.length) fail()
      return when (s[i]) {
        '{' -> obj(depth)
        '[' -> arr(depth)
        '"' -> JStr(str())
        't' -> word("true", JBool(true))
        'f' -> word("false", JBool(false))
        'n' -> word("null", JNull)
        else -> num()
      }
    }

    fun word(w: String, v: J): J {
      if (!s.startsWith(w, i)) fail()
      i += w.length
      return v
    }

    fun obj(depth: Int): J {
      i++ // {
      val out = LinkedHashMap<String, J>()
      ws()
      if (i < s.length && s[i] == '}') {
        i++
        return JObj(out)
      }
      while (true) {
        ws()
        if (i >= s.length || s[i] != '"') fail()
        val k = str()
        ws()
        if (i >= s.length || s[i] != ':') fail()
        i++
        ws()
        val v = value(depth + 1)
        // A key given twice is a document two readers could disagree on.
        if (out.put(k, v) != null) fail()
        ws()
        if (i >= s.length) fail()
        when (s[i]) {
          ',' -> i++
          '}' -> {
            i++
            return JObj(out)
          }
          else -> fail()
        }
      }
    }

    fun arr(depth: Int): J {
      i++ // [
      val out = ArrayList<J>()
      ws()
      if (i < s.length && s[i] == ']') {
        i++
        return JArr(out)
      }
      while (true) {
        ws()
        out.add(value(depth + 1))
        ws()
        if (i >= s.length) fail()
        when (s[i]) {
          ',' -> i++
          ']' -> {
            i++
            return JArr(out)
          }
          else -> fail()
        }
      }
    }

    fun str(): String {
      i++ // opening quote
      val b = StringBuilder()
      while (true) {
        if (i >= s.length) fail()
        val c = s[i++]
        when {
          c == '"' -> break
          c == '\\' -> {
            if (i >= s.length) fail()
            when (s[i++]) {
              '"' -> b.append('"')
              '\\' -> b.append('\\')
              '/' -> b.append('/')
              'b' -> b.append('\b')
              'f' -> b.append('\u000c')
              'n' -> b.append('\n')
              'r' -> b.append('\r')
              't' -> b.append('\t')
              'u' -> {
                if (i + 4 > s.length) fail()
                val h = s.substring(i, i + 4)
                if (!h.all { it in '0'..'9' || it in 'a'..'f' || it in 'A'..'F' }) fail()
                b.append(h.toInt(16).toChar())
                i += 4
              }
              else -> fail()
            }
          }
          c < ' ' -> fail()
          else -> b.append(c)
        }
      }
      val out = b.toString()
      // A lone surrogate, written raw or escaped, is not text.
      var k = 0
      while (k < out.length) {
        val c = out[k]
        if (Character.isHighSurrogate(c)) {
          if (k + 1 >= out.length || !Character.isLowSurrogate(out[k + 1])) fail()
          k += 2
        } else {
          if (Character.isLowSurrogate(c)) fail()
          k++
        }
      }
      return out
    }

    fun num(): J {
      val start = i
      if (i < s.length && s[i] == '-') i++
      if (i >= s.length) fail()
      if (s[i] == '0') {
        i++
      } else if (s[i] in '1'..'9') {
        while (i < s.length && s[i] in '0'..'9') i++
      } else {
        fail()
      }
      if (i < s.length && s[i] == '.') {
        i++
        val d = i
        while (i < s.length && s[i] in '0'..'9') i++
        if (i == d) fail()
      }
      if (i < s.length && (s[i] == 'e' || s[i] == 'E')) {
        i++
        if (i < s.length && (s[i] == '+' || s[i] == '-')) i++
        val d = i
        while (i < s.length && s[i] in '0'..'9') i++
        if (i == d) fail()
      }
      if (i - start > 32) fail()
      return JNum(s.substring(start, i))
    }
  }
}

// RawJson is already-written JSON, for Json.obj to embed as it is.
class RawJson(val text: String)

// Small typed readers, each null when the field is missing or of another type.
fun JObj.str(key: String): String? = (fields[key] as? JStr)?.value

fun JObj.long(key: String): Long? = (fields[key] as? JNum)?.long

fun JObj.bool(key: String): Boolean? = (fields[key] as? JBool)?.value

fun JObj.obj(key: String): JObj? = fields[key] as? JObj

fun JObj.arr(key: String): JArr? = fields[key] as? JArr
