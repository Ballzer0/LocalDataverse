package catalog

import "errors"

// UserLabel returns the preferred translation or the local base-language
// translation. Never substitute an unrelated language. Duplicate labels in
// the chosen language are ambiguous; callers decide how to report that error.
func UserLabel(labels []LocalizedLabel, userLanguage int) (*LocalizedLabel, error) {
	if userLanguage <= 0 {
		userLanguage = DefaultUserLanguage
	}
	find := func(language int) (*LocalizedLabel, error) {
		var result *LocalizedLabel
		for _, label := range labels {
			if label.LanguageCode != language {
				continue
			}
			if result != nil {
				return nil, errors.New("ambiguous localized label")
			}
			copy := label
			result = &copy
		}
		return result, nil
	}
	label, err := find(userLanguage)
	if err != nil || label != nil || userLanguage == DefaultUserLanguage {
		return label, err
	}
	return find(DefaultUserLanguage)
}
