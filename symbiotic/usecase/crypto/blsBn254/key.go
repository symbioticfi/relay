package blsBn254

import (
	"bytes"
	"fmt"
	"math/big"

	"github.com/consensys/gnark-crypto/ecc/bn254"
	"github.com/consensys/gnark-crypto/ecc/bn254/fp"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/go-errors/errors"
	symbiotic "github.com/symbioticfi/relay/symbiotic/entity"
)

type Signature = symbiotic.RawSignature
type Message = []byte
type MessageHash = symbiotic.RawMessageHash
type CompactPublicKey = symbiotic.CompactPublicKey
type RawPublicKey = symbiotic.RawPublicKey

const (
	RawKeyLength      int = 96
	MessageHashLength int = 32
)

type PublicKey struct {
	g1PubKey bn254.G1Affine
	g2PubKey bn254.G2Affine
}

type PrivateKey struct {
	privateKey *big.Int
}

func NewPrivateKey(b []byte) (*PrivateKey, error) {
	return &PrivateKey{
		privateKey: new(big.Int).SetBytes(b),
	}, nil
}

func HashMessage(msg []byte) MessageHash {
	return crypto.Keccak256(msg)
}

func GenerateKey() (*PrivateKey, error) {
	sk := new(fr.Element)
	var err error

	sk, err = sk.SetRandom()
	if err != nil {
		return nil, errors.Errorf("blsBn254: failed to generate key: %w", err)
	}

	return &PrivateKey{
		privateKey: sk.BigInt(new(big.Int)),
	}, nil
}

func (k *PrivateKey) Bytes() []byte {
	return k.privateKey.Bytes()
}

func (k *PrivateKey) Sign(msg []byte) (Signature, MessageHash, error) {
	// symbiotic using keccak256 for hashing in bls-bn254
	hash := HashMessage(msg)

	g1Hash, err := HashToG1(hash)
	if err != nil {
		return nil, nil, errors.Errorf("blsBn254: failed to map hash to G1: %w", err)
	}

	g1Sig := bn254.G1Affine{}
	g1Sig.ScalarMultiplication(g1Hash, k.privateKey)

	// returns non compressed G1 point
	return g1Sig.Marshal(), hash, nil
}

func HashToG1(data []byte) (*bn254.G1Affine, error) {
	// Convert data to a big integer
	x := new(big.Int).SetBytes(data)

	fpModulus := fp.Modulus()
	// Ensure x is within the field
	x.Mod(x, fpModulus)

	for {
		// Find y coordinate for the current x
		beta, y, err := findYFromX(x)
		if err != nil {
			return nil, err
		}

		// Check if y^2 == beta
		y2 := new(big.Int).Mul(y, y)
		y2.Mod(y2, fpModulus)

		if y2.Cmp(beta) == 0 {
			// Create a G1 point with the found coordinates
			var point bn254.G1Affine
			point.X.SetBigInt(x)
			point.Y.SetBigInt(y)

			return &point, nil
		}

		// Increment x and try again
		x.Add(x, big.NewInt(1))
		x.Mod(x, fpModulus)
	}
}

// FindYFromX calculates the y coordinate for a given x on the BN254 curve
// Returns (beta, y) where beta = x^3 + 3 (mod p) and y = sqrt(beta) if it exists
func findYFromX(x *big.Int) (beta *big.Int, y *big.Int, err error) {
	fpModulus := fp.Modulus()

	// Calculate beta = x^3 + 3 mod p
	beta = new(big.Int).Exp(x, big.NewInt(3), fpModulus) // x^3
	beta.Add(beta, big.NewInt(3))                        // x^3 + 3
	beta.Mod(beta, fpModulus)                            // (x^3 + 3) mod p

	// Calculate y = beta^((p+1)/4) mod p
	// The exponent (p+1)/4 for BN254 is 0xc19139cb84c680a6e14116da060561765e05aa45a1c72a34f082305b61f3f52
	exponent, success := new(big.Int).SetString("c19139cb84c680a6e14116da060561765e05aa45a1c72a34f082305b61f3f52", 16)
	if !success {
		return nil, nil, errors.New("blsBn254: failed to set exponent")
	}

	y = new(big.Int).Exp(beta, exponent, fpModulus)

	return beta, y, nil
}

func (k *PrivateKey) PublicKey() symbiotic.PublicKey {
	g1PubKey := bn254.G1Affine{}
	g2PubKey := bn254.G2Affine{}

	// Get the generators for G1 and G2
	_, _, g1Gen, g2Gen := bn254.Generators()

	// Compute public keys by scalar multiplication with generators
	g1PubKey.ScalarMultiplication(&g1Gen, k.privateKey)
	g2PubKey.ScalarMultiplication(&g2Gen, k.privateKey)

	return &PublicKey{
		g1PubKey: g1PubKey,
		g2PubKey: g2PubKey,
	}
}

func NewPublicKey(g1PubKey bn254.G1Affine, g2PubKey bn254.G2Affine) *PublicKey {
	return &PublicKey{
		g1PubKey: g1PubKey,
		g2PubKey: g2PubKey,
	}
}

func (k *PublicKey) Verify(msg Message, sig Signature) error {
	return k.VerifyWithHash(HashMessage(msg), sig)
}

func (k *PublicKey) VerifyWithHash(msgHash MessageHash, sig Signature) error {
	if len(msgHash) != MessageHashLength {
		return errors.Errorf("blsBn254: invalid message hash length")
	}

	// Hash the message to a point on G1
	g1Hash, err := HashToG1(msgHash)
	if err != nil {
		return errors.Errorf("blsBn254: failed to hash message to G1: %w", err)
	}

	g1Sig := bn254.G1Affine{}
	_, err = g1Sig.SetBytes(sig)
	if err != nil {
		return errors.Errorf("blsBn254: failed to set big into G1: %w", err)
	}
	// gnark also decodes compressed points, which the contract cannot read
	if !bytes.Equal(g1Sig.Marshal(), sig) {
		return errors.Errorf("blsBn254: signature is not in canonical uncompressed encoding")
	}

	// A zero key would make the keypair binding below vacuous.
	if k.g1PubKey.IsInfinity() {
		return errors.Errorf("blsBn254: zero public key")
	}

	_, _, g1Gen, g2Gen := bn254.Generators()
	var negG2Gen bn254.G2Affine
	negG2Gen.Neg(&g2Gen)

	// Folds two equations under a Fiat-Shamir challenge: the signature check
	// e(H(m), G2) == e(sig, g2Gen), and the keypair binding
	// e(G1, g2Gen) == e(g1Gen, G2). Without the binding, a G2 taken from an
	// untrusted message is never tied to the G1 a validator is identified by,
	// so anyone could sign under someone else's identity. Mirrors
	// SigBlsBn254.verify in the relay contracts.
	alpha := keypairChallenge(&g1Sig, &k.g1PubKey, &k.g2PubKey, g1Hash)

	var sigTerm, msgTerm bn254.G1Affine
	sigTerm.ScalarMultiplication(&k.g1PubKey, alpha).Add(&sigTerm, &g1Sig)
	msgTerm.ScalarMultiplication(&g1Gen, alpha).Add(&msgTerm, g1Hash)

	g1P := [2]bn254.G1Affine{sigTerm, msgTerm}
	g1Q := [2]bn254.G2Affine{negG2Gen, k.g2PubKey}

	ok, err := bn254.PairingCheck(g1P[:], g1Q[:])
	if err != nil {
		return errors.Errorf("blsBn254: pairing check failed: %w", err)
	}
	if !ok {
		return errors.Errorf("blsBn254: invalid signature")
	}
	return nil
}

// keypairChallenge commits to every point so the two folded equations cannot be
// made to cancel each other out.
func keypairChallenge(sig, g1PubKey *bn254.G1Affine, g2PubKey *bn254.G2Affine, msg *bn254.G1Affine) *big.Int {
	sigBytes := sig.Marshal()
	g1Bytes := g1PubKey.Marshal()
	g2Bytes := g2PubKey.Marshal()
	msgBytes := msg.Marshal()

	h := crypto.Keccak256(sigBytes, g1Bytes, g2Bytes, msgBytes)
	return new(big.Int).Mod(new(big.Int).SetBytes(h), fr.Modulus())
}

// OnChain might be one way operation, meaning that it's impossible to reconstruct PublicKey from compact
func (k *PublicKey) OnChain() CompactPublicKey {
	return k.g1PubKey.Marshal()
}

func (k *PublicKey) Raw() RawPublicKey {
	g1Bytes := k.g1PubKey.Bytes()
	g2Bytes := k.g2PubKey.Bytes()

	// combined g1 and g2 [compressed]
	return append(g1Bytes[:], g2Bytes[:]...)
}

func (k *PublicKey) G2() *bn254.G2Affine {
	return &k.g2PubKey
}

func (k *PublicKey) MarshalText() (text []byte, err error) {
	g1Bytes := k.g1PubKey.Bytes()
	g2Bytes := k.g2PubKey.Bytes()
	return fmt.Appendf(nil, "G1/%s;G2/%s", hexutil.Encode(g1Bytes[:]), hexutil.Encode(g2Bytes[:])), nil
}

func FromRaw(rawKey RawPublicKey) (*PublicKey, error) {
	if rawKey == nil {
		return nil, errors.New("blsBn254: nil raw key")
	}
	if len(rawKey) != RawKeyLength {
		return nil, errors.Errorf("blsBn254: invalid raw key length, expected %d, got %d", RawKeyLength, len(rawKey))
	}
	g1 := bn254.G1Affine{}
	g2 := bn254.G2Affine{}

	err := g1.Unmarshal(rawKey[:32])
	if err != nil {
		return nil, errors.Errorf("blsBn254: failed to unmarshal G1 pubkey: %w", err)
	}
	err = g2.Unmarshal(rawKey[32:])
	if err != nil {
		return nil, errors.Errorf("blsBn254: failed to unmarshal G2 pubkey: %w", err)
	}
	return &PublicKey{g1, g2}, nil
}

func FromPrivateKey(privateKey *PrivateKey) symbiotic.PublicKey {
	return privateKey.PublicKey()
}
