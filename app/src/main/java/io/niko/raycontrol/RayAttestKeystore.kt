package io.niko.raycontrol

import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.MessageDigest
import java.security.PrivateKey
import java.security.Signature
import java.security.spec.ECGenParameterSpec

/**
 * The app-attest keys in Android Keystore (app-attest-client.md §3.1): ECDSA P-256 in the TEE, made with the node's
 * challenge c, never exported. One per node and per registration ([RayAttestKeys.aliasOf]).
 */
object RayAttestKeystore {
    private const val PROVIDER = "AndroidKeyStore"

    private fun keystore(): KeyStore = KeyStore.getInstance(PROVIDER).apply { load(null) }

    private fun b64(bytes: ByteArray): String = Base64.encodeToString(bytes, Base64.URL_SAFE or Base64.NO_PADDING or Base64.NO_WRAP)

    /** SHA-256 of the key's SubjectPublicKeyInfo: the node's key_id and the `key` of its verdict. */
    fun keyIdOf(alias: String): ByteArray? =
        keystore().getCertificate(alias)?.publicKey?.encoded?.let { MessageDigest.getInstance("SHA-256").digest(it) }

    fun keyIdText(alias: String): String? = keyIdOf(alias)?.let(::b64)

    /**
     * A new key [alias] made with [challenge] (c, §3.3); its attestation chain, leaf first, each certificate DER in
     * base64url, as the registration sends it.
     */
    fun create(alias: String, challenge: ByteArray): List<String> {
        val generator = KeyPairGenerator.getInstance(KeyProperties.KEY_ALGORITHM_EC, PROVIDER)
        generator.initialize(
            KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_SIGN)
                .setAlgorithmParameterSpec(ECGenParameterSpec("secp256r1"))
                .setDigests(KeyProperties.DIGEST_SHA256)
                .setAttestationChallenge(challenge)
                .build()
        )
        generator.generateKeyPair()
        val chain = keystore().getCertificateChain(alias) ?: throw Exception("app-attest: no attestation chain for the new key")
        return chain.map { b64(it.encoded) }
    }

    /** [message] signed SHA256withECDSA with key [alias] (DER), and its key_id; null when there is no such key. */
    fun sign(alias: String, message: ByteArray): Pair<ByteArray, ByteArray>? {
        val store = keystore()
        val key = store.getKey(alias, null) as? PrivateKey ?: return null
        val keyId = keyIdOf(alias) ?: return null
        val signature = Signature.getInstance("SHA256withECDSA").run {
            initSign(key)
            update(message)
            sign()
        }
        return keyId to signature
    }

    fun delete(alias: String) {
        runCatching { keystore().deleteEntry(alias) }
    }

    /** The app-attest aliases in the Keystore, with when each was made (ms), for the cleanup. */
    fun aliases(): List<Pair<String, Long>> {
        val store = keystore()
        return store.aliases().toList().filter { it.startsWith(RayAttestKeys.PREFIX) }
            .map { it to (store.getCreationDate(it)?.time ?: 0L) }
    }
}
