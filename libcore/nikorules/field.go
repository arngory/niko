package nikorules

// ParseField reads the subscription's rules field (rules-v1 §5) from its bytes as the node record keeps them, and
// says what of it was not taken as written. It answers nil for no field and for a field of an unknown v ("Неизвестную
// v клиент пропускает целиком"). A stub until the field's parser is written: it answers nil.
func ParseField(rules []byte) (*Field, []Warning) {
	return nil, nil
}
