// sesign keeps the "current" release-signing key in this Mac's Secure Enclave (ADR 0017).
//
// The private key is made inside the Secure Enclave and never leaves it. What sesign writes to
// the key file is an opaque handle that only this Mac's Secure Enclave can use; it is not the key
// and is useless on any other machine. Every signature needs Touch ID with the fingerprints enrolled
// when the key was made: adding or removing a fingerprint ends the key (rotate to `next`).
//
// The signature is the same thing `openssl dgst -sha256 -sign` writes: a DER ECDSA P-256 signature
// over SHA-256 of the exact file bytes, so the installer, the wrapper and `serverdock` verify it
// unchanged.
//
// Build:  swiftc -O build/sesign/sesign.swift -o bin/sesign
// Usage:
//   sesign generate --key FILE --pub FILE    make a new key; writes the handle (0600) and the public key PEM
//   sesign sign --key FILE --in FILE --out FILE
//   sesign pub --key FILE --pub FILE         write the public key PEM again from the handle
//
// It never overwrites a file, reads no environment and talks to no network.

import CryptoKit
import Foundation
import LocalAuthentication
import Security

let maxManifestBytes = 16 * 1024 // the manifest limit in ADR 0017

func die(_ msg: String) -> Never {
    FileHandle.standardError.write(Data("sesign: \(msg)\n".utf8))
    exit(1)
}

func hex(_ bytes: some Sequence<UInt8>) -> String {
    bytes.map { String(format: "%02x", $0) }.joined()
}

// The key id: the first 16 hex digits of SHA-256 of the public key's DER (RELEASING.md).
func keyID(_ pub: P256.Signing.PublicKey) -> String {
    String(hex(SHA256.hash(data: pub.derRepresentation)).prefix(16))
}

func readFile(_ path: String, limit: Int) -> Data {
    guard let h = FileHandle(forReadingAtPath: path) else { die("cannot read \(path)") }
    defer { try? h.close() }
    guard let d = try? h.read(upToCount: limit + 1) ?? Data() else { die("cannot read \(path)") }
    if d.count > limit { die("\(path) is larger than \(limit) bytes") }
    return d
}

// Creates the file only if it does not exist yet, with the given mode. Returns an error, or nil.
func tryWriteNew(_ path: String, _ data: Data, mode: mode_t) -> String? {
    let fd = open(path, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW, mode)
    if fd < 0 { return "cannot create \(path) (\(String(cString: strerror(errno)))); sesign never overwrites a file" }
    let ok = data.withUnsafeBytes { buf in write(fd, buf.baseAddress, buf.count) == buf.count }
    let synced = fsync(fd) == 0
    if close(fd) != 0 || !ok || !synced {
        unlink(path)
        return "cannot write \(path)"
    }
    return nil
}

func writeNew(_ path: String, _ data: Data, mode: mode_t) {
    if let e = tryWriteNew(path, data, mode: mode) { die(e) }
}

// Only printable ASCII reaches the terminal, so the manifest cannot move the cursor or rewrite lines.
func printable(_ s: Substring) -> String {
    s.unicodeScalars.map { (0x20...0x7e).contains($0.value) ? String($0) : "?" }.joined()
}

func loadKey(_ path: String, reason: String?) -> SecureEnclave.P256.Signing.PrivateKey {
    let handle = readFile(path, limit: 4096)
    let ctx = LAContext()
    if let reason { ctx.localizedReason = reason }
    guard let key = try? SecureEnclave.P256.Signing.PrivateKey(dataRepresentation: handle, authenticationContext: ctx) else {
        die("\(path) is not a Secure Enclave key handle made on this Mac")
    }
    return key
}

func flags(_ args: ArraySlice<String>, _ names: [String]) -> [String: String] {
    var out: [String: String] = [:]
    var it = args.makeIterator()
    while let a = it.next() {
        guard a.hasPrefix("--"), names.contains(String(a.dropFirst(2))) else { die("unknown argument \(a)") }
        guard let v = it.next(), !v.isEmpty else { die("\(a) needs a value") }
        if out[String(a.dropFirst(2))] != nil { die("\(a) given twice") }
        out[String(a.dropFirst(2))] = v
    }
    for n in names where out[n] == nil { die("--\(n) is required") }
    return out
}

let args = CommandLine.arguments
guard args.count >= 2 else {
    die("usage: sesign generate --key FILE --pub FILE | sign --key FILE --in FILE --out FILE | pub --key FILE --pub FILE")
}

switch args[1] {
case "generate":
    let f = flags(args.dropFirst(2), ["key", "pub"])
    guard SecureEnclave.isAvailable else { die("this Mac has no Secure Enclave") }
    var err: Unmanaged<CFError>?
    // Touch ID for every use with the current fingerprint set, no password fallback; this device only, never syncs.
    guard let ac = SecAccessControlCreateWithFlags(
        nil, kSecAttrAccessibleWhenUnlockedThisDeviceOnly, [.privateKeyUsage, .biometryCurrentSet], &err
    ) else { die("cannot create the access control: \(err!.takeRetainedValue())") }
    let key: SecureEnclave.P256.Signing.PrivateKey
    do { key = try SecureEnclave.P256.Signing.PrivateKey(accessControl: ac) } catch { die("cannot create the key: \(error)") }
    if FileManager.default.fileExists(atPath: f["pub"]!) { die("\(f["pub"]!) exists; sesign never overwrites a file") }
    writeNew(f["key"]!, key.dataRepresentation, mode: 0o600)
    if let e = tryWriteNew(f["pub"]!, Data((key.publicKey.pemRepresentation + "\n").utf8), mode: 0o644) {
        unlink(f["key"]!) // no half-made key: the next run starts clean
        die(e)
    }
    print("key id \(keyID(key.publicKey))")
    print("public key: \(f["pub"]!)")
    print("key handle: \(f["key"]!) (works only on this Mac; do not commit it)")

case "sign":
    let f = flags(args.dropFirst(2), ["key", "in", "out"])
    let data = readFile(f["in"]!, limit: maxManifestBytes)
    let digest = hex(SHA256.hash(data: data))
    if FileManager.default.fileExists(atPath: f["out"]!) { die("\(f["out"]!) exists; sesign never overwrites a file") }
    let firstLine = String(decoding: data.prefix(200), as: UTF8.self).split(separator: "\n").first ?? ""
    print("signing \(f["in"]!): \(data.count) bytes, sha256 \(digest)")
    print("first line: \(printable(firstLine))")
    let name = printable(URL(fileURLWithPath: f["in"]!).lastPathComponent[...])
    let key = loadKey(f["key"]!, reason: "sign the ServerDock release file \(name) (sha256 \(digest.prefix(16)))")
    let sig: P256.Signing.ECDSASignature
    do { sig = try key.signature(for: data) } catch { die("signing failed or was cancelled: \(error)") }
    guard key.publicKey.isValidSignature(sig, for: data) else { die("the new signature does not verify; nothing written") }
    writeNew(f["out"]!, sig.derRepresentation, mode: 0o644)
    print("signed with key id \(keyID(key.publicKey)); wrote \(f["out"]!) (\(sig.derRepresentation.count) bytes)")

case "pub":
    let f = flags(args.dropFirst(2), ["key", "pub"])
    let key = loadKey(f["key"]!, reason: nil)
    writeNew(f["pub"]!, Data((key.publicKey.pemRepresentation + "\n").utf8), mode: 0o644)
    print("key id \(keyID(key.publicKey))")

default:
    die("unknown command \(args[1])")
}
