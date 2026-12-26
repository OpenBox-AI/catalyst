import CryptoKit
import Foundation

private typealias EnclaveKey = SecureEnclave.P256.Signing.PrivateKey
private let maxReference = 4096

// Go's crypto.Signer has already hashed the certificate. Select the Digest
// overload explicitly so CryptoKit does not hash those bytes a second time.
private struct CertificateDigest: Digest {
    static let byteCount = 32
    let bytes: Data

    func withUnsafeBytes<R>(_ body: (UnsafeRawBufferPointer) throws -> R) rethrows -> R {
        try bytes.withUnsafeBytes(body)
    }
}

// In-process ABI. Positive results are bytes written. No pointer survives
// the call, and no native error details or key material reach diagnostics.
@_cdecl("openbox_relay_generate")
public func generate(_ output: UnsafeMutablePointer<UInt8>, _ capacity: Int) -> Int {
    autoreleasepool {
        guard SecureEnclave.isAvailable,
              let key = try? EnclaveKey(),
              (1...maxReference).contains(key.dataRepresentation.count),
              key.dataRepresentation.count <= capacity else { return 0 }
        key.dataRepresentation.copyBytes(to: output, count: key.dataRepresentation.count)
        return key.dataRepresentation.count
    }
}

private func restore(_ input: UnsafePointer<UInt8>, _ count: Int) -> EnclaveKey? {
    guard SecureEnclave.isAvailable, (1...maxReference).contains(count) else { return nil }
    return try? EnclaveKey(dataRepresentation: Data(bytes: input, count: count))
}

@_cdecl("openbox_relay_public")
public func publicKey(_ input: UnsafePointer<UInt8>, _ count: Int,
                      _ output: UnsafeMutablePointer<UInt8>, _ capacity: Int) -> Int {
    autoreleasepool {
        guard let key = restore(input, count) else { return 0 }
        let point = key.publicKey.x963Representation
        guard point.count == 65, point.count <= capacity else { return 0 }
        point.copyBytes(to: output, count: point.count)
        return point.count
    }
}

@_cdecl("openbox_relay_sign")
public func sign(_ input: UnsafePointer<UInt8>, _ count: Int,
                 _ digest: UnsafePointer<UInt8>, _ size: Int,
                 _ output: UnsafeMutablePointer<UInt8>, _ capacity: Int) -> Int {
    autoreleasepool {
        guard size == CertificateDigest.byteCount, let key = restore(input, count) else { return 0 }
        let hash = CertificateDigest(bytes: Data(bytes: digest, count: size))
        guard let der = try? key.signature(for: hash).derRepresentation,
              der.count <= capacity else { return 0 }
        der.copyBytes(to: output, count: der.count)
        return der.count
    }
}
