package py

func AlignOrder(value, template Value) Value {
	switch current := value.(type) {
	case *Dict:
		previous, ok := template.(*Dict)
		if !ok || len(previous.Pairs) == 0 {
			return current
		}
		index := make(map[string]int, len(current.Pairs))
		for i, pair := range current.Pairs {
			index[pair.Key] = i
		}
		used := make([]bool, len(current.Pairs))
		aligned := make([]Pair, 0, len(current.Pairs))
		for _, pair := range previous.Pairs {
			if i, ok := index[pair.Key]; ok && !used[i] {
				used[i] = true
				aligned = append(aligned, Pair{pair.Key, AlignOrder(current.Pairs[i].Value, pair.Value)})
			}
		}
		for i, pair := range current.Pairs {
			if !used[i] {
				aligned = append(aligned, Pair{pair.Key, AlignOrder(pair.Value, siblingTemplate(previous))})
			}
		}
		current.Pairs = aligned
		return current
	case []Value:
		previous, ok := template.([]Value)
		if !ok || len(previous) == 0 {
			return current
		}
		for i := range current {
			model := previous[len(previous)-1]
			if i < len(previous) {
				model = previous[i]
			}
			current[i] = AlignOrder(current[i], model)
		}
		return current
	}
	return value
}

func siblingTemplate(previous *Dict) Value {
	if len(previous.Pairs) == 0 {
		return nil
	}
	return previous.Pairs[len(previous.Pairs)-1].Value
}
